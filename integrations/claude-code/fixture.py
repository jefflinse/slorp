"""What the Claude Code smoke runs on: a loopback model, a home of its own, and a terminal to type into."""

from contextlib import contextmanager
import fcntl
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import pty
import re
import shutil
import signal
import struct
import subprocess
import tempfile
import termios
import threading
import time

VERSION = '2.1.333'
# How long after one piece of a streamed answer the next is sent, in seconds.
PACE = 0.05
KEY = 'sk-ant-fixture-0000000000000000000000000000'


def wait_for(check, seconds, what):
    deadline = time.time() + seconds
    while time.time() < deadline:
        found = check()
        if found:
            return found
        time.sleep(0.05)
    raise AssertionError(f'timed out after {seconds}s waiting for {what}')


class Model:
    """A loopback Messages API that answers from directions written in the prompt.

    A prompt is a list of steps separated by ';;'. Each model response is any
    number of 'note TEXT' steps, each a text block, followed by one of:
      say TEXT            final answer
      stream N [NAME]     final answer of N pieces, each sent PACE seconds after the last; with NAME, the second
                          half waits for release(NAME)
      read FILE           the Read tool on FILE
      write FILE TEXT     the Write tool, writing TEXT to FILE
      spawn TASK          the Agent tool, starting a subagent whose prompt is TASK; it runs beside its session,
                          which is answered at once and woken when the subagent ends
      refuse TEXT         final answer, stopped as a refusal
      empty               no content at all
      fail STATUS         an API error of that HTTP status in place of a response
    and ahead of a response, 'hold NAME' keeps all of it back until release(NAME)
    and 'weigh N' has it report N input tokens in place of 10.
    Which response is sent is the count of responses already made to the last
    prompt, so one follows each tool result and each time a subagent ending
    wakes its session. A prompt with no step left, and any request that offers
    no tools, is answered 'fixture answer'.
    """

    def __init__(self):
        self.requests = []
        self.lock = threading.Lock()
        self.gates, self.waiting = {}, set()
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def log_message(self, *args):
                pass

            def answer(self, status, payload=b'', kind='application/json'):
                self.send_response(status)
                self.send_header('content-type', kind)
                self.send_header('content-length', str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

            def do_GET(self):
                outer.record({'method': 'GET', 'path': self.path})
                self.answer(404)

            def do_POST(self):
                raw = self.rfile.read(int(self.headers.get('content-length', 0)))
                try:
                    body = json.loads(raw)
                except ValueError:
                    body = None
                outer.record({'method': 'POST', 'path': self.path, 'body': body})
                path = self.path.split('?')[0]
                if path.endswith('/messages/count_tokens'):
                    return self.answer(200, b'{"input_tokens": 10}')
                if not path.endswith('/messages') or body is None:
                    return self.answer(404)
                reply = outer.respond(body)
                if reply['hold']:
                    outer.wait(reply['hold'])
                if reply['status']:
                    kind = 'invalid_request_error' if reply['status'] < 500 else 'api_error'
                    error = {'type': 'error', 'error': {'type': kind, 'message': f'fixture error {reply["status"]}'}}
                    return self.answer(reply['status'], json.dumps(error).encode())
                blocks, pause = reply['blocks'], reply['pause']
                message = {'id': f'msg_fixture{len(outer.requests):04d}', 'type': 'message', 'role': 'assistant',
                           'model': body.get('model', 'fixture'), 'content': [], 'stop_reason': None, 'stop_sequence': None,
                           'usage': {'input_tokens': reply['tokens'], 'output_tokens': 1}}
                stop = reply['stop'] or ('tool_use' if any(b['type'] == 'tool_use' for b in blocks) else 'end_turn')
                if not body.get('stream'):
                    whole = [dict(b, text=''.join(b['text'])) if b['type'] == 'text' else b for b in blocks]
                    return self.answer(200, json.dumps(dict(message, content=whole, stop_reason=stop)).encode())
                self.send_response(200)
                self.send_header('content-type', 'text/event-stream')
                self.send_header('transfer-encoding', 'chunked')
                self.end_headers()
                # A turn interrupted half-way closes the connection under the answer.
                try:
                    self.chunk({'type': 'message_start', 'message': message})
                    for index, block in enumerate(blocks):
                        outer.stream(self.chunk, index, block, pause)
                    self.chunk({'type': 'message_delta', 'delta': {'stop_reason': stop, 'stop_sequence': None},
                                'usage': {'output_tokens': 10}})
                    self.chunk({'type': 'message_stop'})
                    self.wfile.write(b'0\r\n\r\n')
                except (BrokenPipeError, ConnectionResetError):
                    self.close_connection = True

            def chunk(self, event):
                data = f"event: {event['type']}\ndata: {json.dumps(event)}\n\n".encode()
                self.wfile.write(f'{len(data):x}\r\n'.encode() + data + b'\r\n')
                self.wfile.flush()

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.server.daemon_threads = True
        self.url = f'http://127.0.0.1:{self.server.server_address[1]}'
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def record(self, request):
        with self.lock:
            self.requests.append(request)

    def captured(self):
        with self.lock:
            return list(self.requests)

    def gate(self, name):
        with self.lock:
            return self.gates.setdefault(name, threading.Event())

    def wait(self, name):
        with self.lock:
            self.waiting.add(name)
        assert self.gate(name).wait(120), f'gate {name} was never released'
        with self.lock:
            self.waiting.discard(name)

    def held(self, name):
        """Whether a response is being kept back at this gate."""
        with self.lock:
            return name in self.waiting

    def release(self, name):
        self.gate(name).set()

    def close(self):
        for name in list(self.gates):
            self.release(name)
        self.server.shutdown()
        self.server.server_close()

    @staticmethod
    def pieces(count):
        """The pieces a 'stream COUNT' step answers in."""
        return [f'piece{n:02d} ' for n in range(count)]

    def stream(self, send, index, block, pause):
        """Send one content block as it would be generated."""
        if block['type'] == 'tool_use':
            send({'type': 'content_block_start', 'index': index, 'content_block': dict(block, input={})})
            send({'type': 'content_block_delta', 'index': index,
                  'delta': {'type': 'input_json_delta', 'partial_json': json.dumps(block['input'])}})
        else:
            send({'type': 'content_block_start', 'index': index, 'content_block': {'type': 'text', 'text': ''}})
            for n, piece in enumerate(block['text']):
                if pause and n == len(block['text']) // 2:
                    self.wait(pause)
                if len(block['text']) > 1:
                    time.sleep(PACE)
                send({'type': 'content_block_delta', 'index': index, 'delta': {'type': 'text_delta', 'text': piece}})
        send({'type': 'content_block_stop', 'index': index})

    def respond(self, body):
        """How to answer a request: its content blocks, a text block's text in pieces; the gate its last
        block waits at half-way and the gate all of it waits at; the HTTP status of an error to answer in
        its place; its stop reason when the blocks do not decide it; and the input tokens it reports."""
        prompt, answered = '', 0
        for message in body.get('messages', []):
            content = message.get('content')
            if message.get('role') == 'assistant':
                answered += 1
            if message.get('role') != 'user':
                continue
            for part in ([{'type': 'text', 'text': content}] if isinstance(content, str) else content):
                if part.get('type') == 'text' and not part['text'].lstrip().startswith('<'):
                    prompt, answered = part['text'], 0
        responses, notes, ahead = [], [], {}
        for step in (s.strip() for s in prompt.split(';;')):
            verb, _, rest = step.partition(' ')
            use = {'type': 'tool_use', 'id': f'toolu_fixture{len(self.requests):04d}{len(responses):02d}'}
            if verb == 'note':
                notes.append({'type': 'text', 'text': [rest]})
                continue
            if verb in ('hold', 'weigh'):
                ahead[verb] = rest
                continue
            last, pause, stop, status = None, None, None, None
            if verb in ('say', 'refuse'):
                last, stop = {'type': 'text', 'text': [rest]}, 'refusal' if verb == 'refuse' else None
            elif verb == 'stream':
                count, _, pause = rest.partition(' ')
                last = {'type': 'text', 'text': self.pieces(int(count))}
            elif verb == 'read':
                last = dict(use, name='Read', input={'file_path': rest})
            elif verb == 'write':
                path, _, text = rest.partition(' ')
                last = dict(use, name='Write', input={'file_path': path, 'content': text})
            elif verb == 'spawn':
                last = dict(use, name='Agent', input={'description': 'fixture task', 'prompt': rest,
                                                      'subagent_type': 'general-purpose'})
            elif verb == 'fail':
                status = int(rest)
            elif verb != 'empty':
                continue
            responses.append({'blocks': notes + ([last] if last else []), 'pause': pause or None, 'stop': stop,
                              'status': status, 'hold': ahead.get('hold'), 'tokens': int(ahead.get('weigh', 10))})
            notes, ahead = [], {}
        if not body.get('tools') or answered >= len(responses):
            return {'blocks': [{'type': 'text', 'text': ['fixture answer']}], 'pause': None, 'stop': None,
                    'status': None, 'hold': None, 'tokens': 10}
        return responses[answered]


class Terminal:
    """Claude Code's terminal UI in a pseudoterminal. Every one spawned is closed when its workspace ends."""

    spawned = []

    def __init__(self, argv, cwd, env):
        self.output = b''
        self.lock = threading.Lock()
        self.exited = False
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            try:
                fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack('HHHH', 50, 160, 0, 0))
                os.chdir(cwd)
                os.execvpe(argv[0], argv, env)
            finally:
                os._exit(127)
        Terminal.spawned.append(self)
        threading.Thread(target=self.read, daemon=True).start()

    def read(self):
        while True:
            try:
                data = os.read(self.fd, 65536)
            except OSError:
                return
            if not data:
                return
            with self.lock:
                self.output += data
            # Answer the terminal queries the UI waits on before it draws.
            try:
                if b'\x1b[6n' in data:
                    os.write(self.fd, b'\x1b[1;1R')
                if b'\x1b[c' in data:
                    os.write(self.fd, b'\x1b[?1;2c')
            except OSError:
                return

    def text(self):
        with self.lock:
            raw = self.output
        return re.sub(r'\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b[=>()][0-9A-B]?', '',
                      raw.decode(errors='replace'))

    def type(self, text):
        os.write(self.fd, text.encode())

    def enter(self, text):
        self.type(text)
        time.sleep(0.3)
        self.type('\r')

    def wait(self, needle, seconds=30):
        """Wait for text on the screen, compared with all whitespace removed: cursor moves stand in for spaces."""
        needle = ''.join(needle.split())
        return wait_for(lambda: needle in ''.join(self.text().split()), seconds, f'terminal text {needle!r}')

    def alive(self):
        if self.exited:
            return False
        try:
            self.exited = os.waitpid(self.pid, os.WNOHANG)[0] != 0
        except ChildProcessError:
            self.exited = True
        return not self.exited

    def close(self):
        if self.alive():
            try:
                self.enter('/exit')
                wait_for(lambda: not self.alive(), 10, 'the terminal to exit')
            except (AssertionError, OSError):
                pass
        if self.alive():
            os.kill(self.pid, signal.SIGKILL)
            os.waitpid(self.pid, 0)
            self.exited = True


@contextmanager
def workspace():
    """A directory for one run, removed with every terminal the run spawned unless SLORP_SMOKE_KEEP=1."""
    root = Path(tempfile.mkdtemp(prefix='slorp-claude-')).resolve()
    try:
        yield root
    finally:
        for n, terminal in enumerate(Terminal.spawned):
            terminal.close()
            (root/f'terminal-{n}.txt').write_text(terminal.text())
        Terminal.spawned.clear()
        if os.environ.get('SLORP_SMOKE_KEEP') == '1':
            print('kept', root, flush=True)
        else:
            shutil.rmtree(root, ignore_errors=True)


def environment(root, model):
    """An environment whose Claude Code has a home of its own under root and model for its API: no account,
    no settings, sessions or plugins of the real home."""
    home = root/'home'
    (home/'.claude').mkdir(parents=True, exist_ok=True)
    env = {k: v for k, v in os.environ.items() if not k.startswith(('CLAUDE', 'ANTHROPIC', 'SLORP'))}
    env.update(HOME=str(home), ANTHROPIC_BASE_URL=model.url, ANTHROPIC_API_KEY=KEY, DISABLE_AUTOUPDATER='1',
               CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1', TERM='xterm-256color')
    return env


def configure(env, slorp, *folders):
    """Have the home's Claude Code past its first-run questions with the key approved and folders trusted,
    and give every session of the home, a background one too, the model and the Slorp at the URL slorp."""
    home = Path(env['HOME'])
    state = {'hasCompletedOnboarding': True, 'theme': 'dark', 'customApiKeyResponses': {'approved': [KEY[-20:]], 'rejected': []},
             'projects': {str(f): {'hasTrustDialogAccepted': True, 'hasCompletedProjectOnboarding': True} for f in folders}}
    (home/'.claude.json').write_text(json.dumps(state))
    carried = ('ANTHROPIC_BASE_URL', 'ANTHROPIC_API_KEY', 'DISABLE_AUTOUPDATER', 'CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC')
    settings = {'env': dict({k: env[k] for k in carried}, SLORP_URL=slorp)}
    (home/'.claude/settings.json').write_text(json.dumps(settings))
    env['SLORP_URL'] = slorp


def claude(env, *args, cwd=None, seconds=60):
    return subprocess.run(['claude', *args], cwd=cwd, env=env, capture_output=True, text=True, timeout=seconds)
