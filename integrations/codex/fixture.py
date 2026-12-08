"""Shared parts of the Codex native gates: an isolated Codex home, a loopback model, protocol clients and terminals."""

import base64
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
import socket
import stat
import struct
import subprocess
import tempfile
import termios
import threading
import time


VERSION = 'codex-cli 0.173.0'
USAGE = {'input_tokens': 12, 'input_tokens_details': {'cached_tokens': 4}, 'output_tokens': 3,
         'output_tokens_details': {'reasoning_tokens': 0}, 'total_tokens': 15}


def wait_for(probe, seconds=30, what=''):
    """Poll probe until it returns something truthy, and return that."""
    deadline = time.time() + seconds
    last = None
    while time.time() < deadline:
        try:
            last = probe()
        except (OSError, AssertionError, KeyError, IndexError) as error:
            last = error
        if last and not isinstance(last, Exception):
            return last
        time.sleep(0.05)
    raise AssertionError(f'timed out after {seconds}s waiting for {what or probe}: {last!r}')


EXISTING = {}
VERIFIED = {}
# Set by fixture-check.py to stand a directory of its own in for the per-user daemon directory.
DIRECTORIES = None
run_command = subprocess.run


class NotOurs(Exception):
    """Something a gate was about to stop or delete cannot be shown to be that run's own."""


class CleanupFailed(Exception):
    """A run's cleanup could not finish, or found something changed that the run did not own."""


def codex_path():
    return shutil.which('codex')


def normal(path):
    """One spelling for a path, whatever aliases lead to it and whether or not its last part exists."""
    path = Path(path)
    return Path(os.path.realpath(path.parent))/path.name


def identity(path):
    status = os.lstat(path)
    return status.st_dev, status.st_ino


def socket_parents():
    places = {Path('/tmp').resolve(), Path(tempfile.gettempdir()).resolve()}
    if os.environ.get('XDG_RUNTIME_DIR'):
        places.add(Path(os.environ['XDG_RUNTIME_DIR']).resolve())
    return places


def daemon_directories():
    """The per-user directories Codex keeps daemon sockets in. A gate looks nowhere else, and acts nowhere else."""
    if DIRECTORIES is not None:
        return {Path(directory).resolve() for directory in DIRECTORIES}
    return {parent/f'codex-daemon-{os.getuid()}' for parent in socket_parents()}


def daemon_sockets():
    """Every file in the daemon directories: normal path to (device, inode, modified)."""
    found = {}
    for directory in daemon_directories():
        if directory.is_dir():
            for entry in directory.iterdir():
                found[str(normal(entry))] = (*identity(entry), entry.lstat().st_mtime_ns)
    return found


def real_control():
    return Path(os.environ.get('CODEX_HOME') or Path.home()/'.codex')/'app-server-control/app-server-control.sock'


def linked(control):
    """Where a control symlink points, in normal spelling; None when it is not a symlink."""
    control = Path(control)
    if not control.is_symlink():
        return None
    return normal(control.parent/os.readlink(control))


@contextmanager
def workspace():
    """A temporary directory short enough to hold a Unix socket path, cleaned up however the run ends.

    Every step of the cleanup runs even when an earlier one fails; what failed is raised once all have run.
    """
    path = Path(tempfile.mkdtemp(prefix='slorp-codex-')).resolve()
    EXISTING[path] = daemon_sockets()
    try:
        yield path
    finally:
        problems, notes = [], []
        for terminal in list(Terminal.spawned):
            try:
                terminal.close()
            except Exception as error:
                problems.append(f'closing terminal {terminal.pid}: {error!r}')
        survivors = [terminal.pid for terminal in Terminal.spawned if terminal.alive()]
        Terminal.spawned.clear()
        if survivors:
            problems.append(f'terminals still running: {survivors}')
        try:
            swept, trouble = sweep(path)
            notes += swept
            problems += trouble
        except Exception as error:
            problems.append(f'cleanup stopped early: {error!r}')
        try:
            now = daemon_sockets()
            changed = [name for name, was in EXISTING[path].items() if now.get(name) != was]
            if changed:
                problems.append(f'daemon sockets that were here before the run have changed: {changed}')
        except Exception as error:
            problems.append(f'the daemon directories could not be compared with how they were: {error!r}')
        EXISTING.pop(path, None)
        VERIFIED.pop(path, None)
        if os.environ.get('SLORP_SMOKE_KEEP'):
            print('Gate files:', path, flush=True)
        else:
            shutil.rmtree(path, ignore_errors=True)
        for note in notes:
            print('Cleanup:', note, flush=True)
        if problems:
            raise CleanupFailed('; '.join(problems))


def predates(root, path):
    """Whether a file was there when the run began, under this name or as the same file under another."""
    before = EXISTING[Path(root)]
    if str(normal(path)) in before:
        return True
    return os.path.lexists(path) and identity(path) in {known[:2] for known in before.values()}


def own_endpoint(root):
    """The daemon socket the run's Codex home points at, once shown to be this run's and no one else's.

    None when the home points at nothing, or at a path where nothing is. NotOurs when it points outside the
    daemon directories this gate inspected, at a file that was there when the run began, at what the real home
    points at, or at something that is not a socket.
    """
    root = Path(root)
    target = linked(root/'home/.codex/app-server-control/app-server-control.sock')
    if target is None:
        return None
    if target.parent not in daemon_directories():
        raise NotOurs(f'{target} is not in a daemon directory this gate inspected')
    if predates(root, target):
        raise NotOurs(f'{target} was there before this run')
    real = linked(real_control())
    if real is not None and (real == target or (os.path.lexists(real) and os.path.lexists(target)
                                                and identity(real) == identity(target))):
        raise NotOurs(f'{target} is the real daemon\'s socket')
    if not os.path.lexists(target):
        return None
    if not stat.S_ISSOCK(os.lstat(target).st_mode):
        raise NotOurs(f'{target} is not a socket')
    VERIFIED.setdefault(root, {})[target] = identity(target)
    return target


def remove_endpoints(root):
    """Unlink each socket this run verified as its own, and its lock, unless either is no longer what it was.

    A socket must still be the same file it was when verified. A lock is judged on its own: a regular file
    that was not there when the run began. Returns what was left alone, and why.
    """
    notes = []
    for target, known in VERIFIED.get(Path(root), {}).items():
        lock = target.with_name(target.name + '.lock')
        for path, wanted in ((target, stat.S_ISSOCK), (lock, stat.S_ISREG)):
            if not os.path.lexists(path):
                continue
            if predates(root, path):
                notes.append(f'left {path} alone: it was there before this run')
            elif not wanted(os.lstat(path).st_mode) or (path == target and identity(path) != known):
                notes.append(f'left {path} alone: it is not the file this run verified')
            else:
                path.unlink()
    return notes


def processes():
    """pid to (parent pid, executable path) for every process in sight."""
    table = {}
    listing = subprocess.run(['ps', '-axo', 'pid=,ppid=,comm='], capture_output=True, text=True).stdout
    for line in listing.splitlines():
        parts = line.split(None, 2)
        if len(parts) == 3:
            pid, parent, executable = int(parts[0]), int(parts[1]), parts[2]
            if Path(f'/proc/{pid}/exe').is_symlink():
                try:
                    executable = os.readlink(f'/proc/{pid}/exe')
                except OSError:
                    pass
            table[pid] = (parent, executable)
    return table


def family(pids):
    """The given processes that still exist, and everything descended from them."""
    table = processes()
    found, frontier = set(), {pid for pid in pids if pid in table}
    while frontier:
        found |= frontier
        frontier = {pid for pid, (parent, _) in table.items() if parent in frontier} - found
    return found


def installed_under(root):
    """Processes whose executable is a file inside root: the daemon a gate's isolated home installed.

    Only an absolute executable path counts. ps reports some processes by bare name (claude, -zsh), and a
    bare name resolves against the current directory, so from inside root it would match every such process.
    """
    prefix = str(Path(root).resolve()) + os.sep
    return {pid for pid, (_, executable) in processes().items()
            if os.path.isabs(executable) and os.path.realpath(executable).startswith(prefix)}


def end(pids, seconds=5):
    """Signal exactly these processes, politely and then not, and return any that are still there."""
    for sig in (signal.SIGTERM, signal.SIGKILL):
        left = set(pids) & set(processes())
        if not left:
            return set()
        for pid in left:
            try:
                os.kill(pid, sig)
            except (ProcessLookupError, PermissionError):
                pass
        deadline = time.time() + seconds
        while set(pids) & set(processes()) and time.time() < deadline:
            time.sleep(0.1)
    return set(pids) & set(processes())


def sweep(root):
    """End the daemon a run's isolated home started and remove its socket. Returns (notes, problems).

    Only what is shown to be the run's is touched: a daemon stopped through its own home, processes whose
    executable is inside root and their descendants, and sockets the run verified. A stop that fails or hangs
    is a problem to report, not a reason to skip the rest.
    """
    notes, problems = [], []
    try:
        target = own_endpoint(root)
    except NotOurs as refusal:
        target = None
        notes.append(f'left the daemon socket alone: {refusal}')
    codex = codex_path()
    if target and codex:
        try:
            run_command([codex, 'app-server', 'daemon', 'stop'], env=environment(root), capture_output=True,
                        timeout=60, check=False)
        except (subprocess.TimeoutExpired, OSError) as error:
            problems.append(f'stopping the run\'s daemon failed: {error!r}')
    left = end(family(installed_under(root)))
    if left:
        problems.append(f'processes installed under {root} would not exit: {sorted(left)}')
    notes += remove_endpoints(root)
    return notes, problems


def environment(root):
    """The environment every Codex process of a gate runs in. Nothing in it points at the real home."""
    home = Path(root)/'home'
    (home/'.codex').mkdir(parents=True, exist_ok=True)
    (Path(root)/'tmp').mkdir(exist_ok=True)
    env = {key: os.environ[key] for key in ('PATH', 'LANG', 'LC_ALL') if key in os.environ}
    env.update(HOME=str(home), CODEX_HOME=str(home/'.codex'), TMPDIR=str(Path(root)/'tmp'),
               TERM='xterm-256color', GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull)
    real, isolated = real_control().parent.parent.resolve(), Path(env['CODEX_HOME']).resolve()
    if isolated == real or real in isolated.parents or isolated in real.parents:
        raise NotOurs(f'{isolated} is not apart from the real Codex home {real}')
    return env


def version(executable, env):
    result = subprocess.check_output([executable, '--version'], env=env, text=True).strip()
    assert result == VERSION, f'Expected {VERSION}, got {result}'
    return result


def configure(env, model, extra='', trusted=()):
    """Write the isolated config.toml: the loopback model, then extra, then trusted directories."""
    lines = ['model = "fixture"', 'model_provider = "loopback"', extra.strip(), '',
             '[model_providers.loopback]', 'name = "Loopback fixture"',
             f'base_url = "http://127.0.0.1:{model.port}/v1"', 'wire_api = "responses"', '']
    for directory in trusted:
        lines += [f'[projects.{json.dumps(str(directory))}]', 'trust_level = "trusted"', '']
    (Path(env['CODEX_HOME'])/'config.toml').write_text('\n'.join(lines))


POLICY = ('approvalPolicy', 'approvalsReviewer', 'sandbox', 'activePermissionProfile')


def policy(started):
    """Everything a thread/start or thread/resume result says about what the thread may do."""
    return {key: started[key] for key in POLICY}


def policy_text(started):
    approval = started['approvalPolicy']
    return f"{approval if isinstance(approval, str) else 'granular'}/{started['sandbox']['type']}"


def stop(proc, seconds=10):
    """End a process this gate started, with its process group and anything descended from it."""
    relatives = family([proc.pid])
    if proc.poll() is None:
        try:
            os.killpg(proc.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        try:
            proc.wait(seconds)
        except subprocess.TimeoutExpired:
            os.killpg(proc.pid, signal.SIGKILL)
            proc.wait(seconds)
    end(relatives - {proc.pid})


PACE = 0.05


class Model:
    """A loopback Responses API that answers from directions written in the prompt.

    A prompt is a list of steps separated by ';;'. Each model response is any
    number of 'note TEXT' steps followed by one of:
      say TEXT            final answer
      big N               final answer of N bytes
      run CMD             exec_command
      escalate CMD        exec_command asking to run unsandboxed
      patch NAME          apply_patch adding file NAME
      ask [QUESTIONS]     request_user_input with a JSON list, or one two-option question by default
      spawn TASK          spawn a subagent whose prompt is TASK
      wait                wait for the spawned agents
      hold N              answer after N seconds
      stream N [NAME]     final answer of N pieces, each sent PACE seconds after the last; with NAME, the second
                          half waits for release(NAME)
    A 'gate NAME' step ahead of one of those keeps that response back until release(NAME).
    Which response is sent is the count of tool outputs since the last user
    message. A prompt with no known step is answered 'fixture answer'.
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

            def do_GET(self):
                outer.record({'method': 'GET', 'path': self.path})
                self.send_response(404)
                self.send_header('content-length', '0')
                self.end_headers()

            def do_POST(self):
                raw = self.rfile.read(int(self.headers.get('content-length', 0)))
                try:
                    body = json.loads(raw)
                except ValueError:
                    body = None
                outer.record({'method': 'POST', 'path': self.path, 'headers': dict(self.headers), 'body': body})
                if not self.path.endswith('/responses') or body is None:
                    self.send_response(404)
                    self.send_header('content-length', '0')
                    self.end_headers()
                    return
                delay, items, gate, stream = outer.respond(body)
                time.sleep(delay)
                if gate:
                    outer.wait(gate)
                events = [{'type': 'response.created', 'response': {'id': 'resp_fixture'}}]
                events += [{'type': 'response.output_item.done', 'item': item} for item in items]
                done = {'type': 'response.completed', 'response': {'id': 'resp_fixture', 'usage': USAGE}}
                self.send_response(200)
                self.send_header('content-type', 'text/event-stream')
                if stream:
                    self.send_header('transfer-encoding', 'chunked')
                    self.end_headers()
                    # A turn interrupted half-way closes the connection under the answer.
                    try:
                        for event in events:
                            self.chunk(event)
                        outer.stream(self.chunk, *stream)
                        self.chunk(done)
                        self.wfile.write(b'0\r\n\r\n')
                    except (BrokenPipeError, ConnectionResetError):
                        self.close_connection = True
                    return
                payload = ''.join(f"event: {e['type']}\ndata: {json.dumps(e)}\n\n" for e in events + [done]).encode()
                self.send_header('content-length', str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

            def chunk(self, event):
                data = f"event: {event['type']}\ndata: {json.dumps(event)}\n\n".encode()
                self.wfile.write(f'{len(data):x}\r\n'.encode() + data + b'\r\n')
                self.wfile.flush()

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.server.daemon_threads = True
        self.port = self.server.server_address[1]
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

    def stream(self, send, pieces, pause):
        """Send one assistant message as it would be generated: opened empty, a delta for each piece, then whole."""
        item = self.message('')
        send({'type': 'response.output_item.added', 'output_index': 0, 'item': dict(item, content=[])})
        for index, piece in enumerate(pieces):
            if pause and index == len(pieces) // 2:
                self.wait(pause)
            time.sleep(PACE)
            send({'type': 'response.output_text.delta', 'item_id': item['id'], 'output_index': 0,
                  'content_index': 0, 'delta': piece})
        item['content'][0]['text'] = ''.join(pieces)
        send({'type': 'response.output_item.done', 'output_index': 0, 'item': item})

    def respond(self, body):
        prompt, outputs = '', 0
        for item in body.get('input', []):
            if item.get('type') == 'message' and item.get('role') == 'user':
                text = ''.join(part.get('text', '') for part in item.get('content', []) if isinstance(part, dict))
                if not text.lstrip().startswith('<'):
                    prompt, outputs = text, 0
            elif item.get('type', '').endswith('_output'):
                outputs += 1
        responses, notes, gate = [], [], None
        for step in (s.strip() for s in prompt.split(';;')):
            verb, _, rest = step.partition(' ')
            if verb == 'note':
                notes.append(rest)
            elif verb == 'gate':
                gate = rest
            elif verb in ('say', 'big', 'run', 'escalate', 'patch', 'ask', 'spawn', 'wait', 'hold', 'stream'):
                responses.append((notes, verb, rest, gate))
                notes, gate = [], None
        if not responses:
            return 0, [self.message('fixture answer')], None, None
        notes, verb, rest, gate = responses[min(outputs, len(responses) - 1)]
        if outputs >= len(responses) and verb not in ('say', 'big', 'stream'):
            return 0, [self.message('done')], None, None
        items = [self.message(note, 'commentary') for note in notes]
        call = f'call_{len(self.captured())}'
        if verb == 'say':
            items.append(self.message(rest))
        elif verb == 'big':
            items.append(self.message('x' * int(rest)))
        elif verb == 'hold':
            return float(rest), items + [self.message('held')], gate, None
        elif verb == 'stream':
            count, _, pause = rest.partition(' ')
            return 0, items, gate, (self.pieces(int(count)), pause.strip())
        elif verb == 'run':
            items.append(self.call(call, 'exec_command', {'cmd': rest}))
        elif verb == 'escalate':
            items.append(self.call(call, 'exec_command', {'cmd': rest, 'sandbox_permissions': 'require_escalated',
                                                          'justification': 'The fixture asks to run this unsandboxed.'}))
        elif verb == 'patch':
            patch = f'*** Begin Patch\n*** Add File: {rest}\n+fixture line\n*** End Patch\n'
            items.append(self.call(call, 'exec_command', {'cmd': f"apply_patch <<'EOF'\n{patch}EOF"}))
        elif verb == 'ask':
            questions = json.loads(rest) if rest else [{
                'id': 'choice', 'header': 'Fixture', 'question': 'Which fixture option?',
                'options': [{'label': 'Alpha', 'description': 'The first.'},
                            {'label': 'Beta', 'description': 'The second.'}]}]
            items.append(self.call(call, 'request_user_input', {'questions': questions}))
        elif verb == 'spawn':
            items.append(self.call(call, 'spawn_agent', {'message': rest}, 'multi_agent_v1'))
        elif verb == 'wait':
            targets = [json.loads(i['output']).get('agent_id') for i in body['input']
                       if i.get('type') == 'function_call_output' and 'agent_id' in str(i.get('output'))]
            items.append(self.call(call, 'wait_agent', {'targets': [t for t in targets if t], 'timeout_ms': 30000},
                                   'multi_agent_v1'))
        return 0, items, gate, None

    @staticmethod
    def message(text, phase='final_answer'):
        return {'type': 'message', 'role': 'assistant', 'id': 'msg_' + os.urandom(6).hex(), 'phase': phase,
                'content': [{'type': 'output_text', 'text': text}]}

    @staticmethod
    def call(call_id, name, arguments, namespace=None):
        item = {'type': 'function_call', 'id': 'fc_' + os.urandom(6).hex(), 'call_id': call_id, 'name': name,
                'arguments': json.dumps(arguments)}
        if namespace:
            item['namespace'] = namespace
        return item


@contextmanager
def app_server(executable, root, env, name='app'):
    """A private Codex app server on a Unix socket, standing in for the daemon."""
    path = Path(root)/f'{name}.sock'
    work = Path(root)/'work'
    work.mkdir(exist_ok=True)
    with open(Path(root)/f'{name}.log', 'a') as log:
        proc = subprocess.Popen([executable, 'app-server', '--listen', f'unix://{path}'], cwd=work, env=env,
                                stdout=log, stderr=log, start_new_session=True)
        try:
            wait_for(path.exists, what=f'{path}')
            yield str(path)
        finally:
            stop(proc)
            path.unlink(missing_ok=True)


class Closed(OSError):
    """A connection to an app server ended, or never became one."""


class Client:
    """A JSON-RPC client of an app server: WebSocket over a Unix socket, one message per text frame."""

    recording = None

    def __init__(self, path, name, capabilities=None, initialize=True, handshake=10):
        self.name, self.frames, self.cursor, self.next = name, [], 0, 0
        self.cond = threading.Condition()
        self.closed = None
        self.buffer = b''
        self.sock = socket.socket(socket.AF_UNIX)
        try:
            head = self.upgrade(path, time.time() + handshake)
        except BaseException:
            self.sock.close()
            raise
        self.headers = {k.strip().lower(): v.strip() for k, v in
                        (line.decode().split(':', 1) for line in head.split(b'\r\n')[1:] if b':' in line)}
        self.write = threading.Lock()
        threading.Thread(target=self.read, daemon=True).start()
        self.hello = None
        if initialize:
            self.hello = self.call('initialize', {'clientInfo': {'name': name, 'title': name, 'version': '0.0.0'},
                                                  'capabilities': capabilities or {}})
            self.notify('initialized', {})

    def upgrade(self, path, deadline):
        """Connect and make the WebSocket upgrade, all before a deadline, and return the response's head."""
        def remaining():
            left = deadline - time.time()
            if left <= 0:
                raise Closed(f'{self.name}: no WebSocket upgrade from {path} in time; got {self.buffer[:120]!r}')
            return left
        try:
            self.sock.settimeout(remaining())
            self.sock.connect(os.path.realpath(path))
            key = base64.b64encode(os.urandom(16)).decode()
            try:
                self.sock.sendall((f'GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\n'
                                   f'Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\n'
                                   f'Sec-WebSocket-Version: 13\r\n\r\n').encode())
                while b'\r\n\r\n' not in self.buffer:
                    self.sock.settimeout(remaining())
                    data = self.sock.recv(4096)
                    if not data:
                        break
                    self.buffer += data
            except ConnectionError:
                pass
            if b'\r\n\r\n' not in self.buffer:
                raise Closed(f'{self.name}: {path} closed during the WebSocket upgrade; got {self.buffer[:120]!r}')
        except socket.timeout:
            raise Closed(f'{self.name}: no WebSocket upgrade from {path} in time; got {self.buffer[:120]!r}') from None
        head, self.buffer = self.buffer.split(b'\r\n\r\n', 1)
        status = head.split(b'\r\n')[0]
        if b' 101 ' not in status + b' ':
            raise Closed(f'{self.name}: {path} refused the WebSocket upgrade: {status!r}')
        self.sock.settimeout(None)
        return head

    def frame(self, opcode, data):
        mask, size = os.urandom(4), len(data)
        head = bytes([0x80 | opcode])
        if size < 126:
            head += bytes([0x80 | size])
        elif size < 65536:
            head += bytes([0x80 | 126]) + struct.pack('>H', size)
        else:
            head += bytes([0x80 | 127]) + struct.pack('>Q', size)
        with self.write:
            self.sock.sendall(head + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(data)))

    def need(self, size):
        while len(self.buffer) < size:
            data = self.sock.recv(1 << 20)
            if not data:
                raise Closed('end of stream')
            self.buffer += data

    def read(self):
        partial = b''
        try:
            while True:
                self.need(2)
                first, size, offset = self.buffer[0], self.buffer[1] & 0x7f, 2
                if size == 126:
                    self.need(4)
                    size, offset = struct.unpack('>H', self.buffer[2:4])[0], 4
                elif size == 127:
                    self.need(10)
                    size, offset = struct.unpack('>Q', self.buffer[2:10])[0], 10
                self.need(offset + size)
                payload, self.buffer = self.buffer[offset:offset + size], self.buffer[offset + size:]
                opcode = first & 0x0f
                if opcode == 9:
                    self.frame(10, payload)
                elif opcode == 8:
                    code = struct.unpack('>H', payload[:2])[0] if len(payload) >= 2 else 0
                    raise Closed(f'close {code} {payload[2:].decode(errors="replace")}')
                elif opcode in (0, 1, 2):
                    partial += payload
                    if first & 0x80:
                        message, partial = json.loads(partial), b''
                        self.keep('recv', message)
        except (Closed, OSError, ValueError) as error:
            with self.cond:
                self.closed = str(error) or type(error).__name__
                self.cond.notify_all()

    def keep(self, direction, message):
        with self.cond:
            if direction == 'recv':
                self.frames.append(message)
                self.cond.notify_all()
        if Client.recording is not None:
            Client.recording.append({'client': self.name, 'direction': direction, 'message': message})

    def send(self, message):
        self.keep('send', message)
        self.frame(1, json.dumps(message).encode())

    def notify(self, method, params):
        self.send({'method': method, 'params': params})

    def request(self, method, params):
        self.next += 1
        self.send({'id': self.next, 'method': method, 'params': params})
        return self.next

    def result(self, request, seconds=60):
        """The response to a request: its result, or the whole message when it is an error."""
        def answered():
            return next((f for f in self.frames if f.get('id') == request and 'method' not in f), None)
        with self.cond:
            if not self.cond.wait_for(lambda: answered() or self.closed, seconds):
                raise AssertionError(f'{self.name}: no response to request {request}')
            message = answered()
            if message is None:
                raise Closed(self.closed)
        return message['result'] if 'result' in message else message

    def call(self, method, params, seconds=60):
        return self.result(self.request(method, params), seconds)

    def respond(self, request, result):
        self.send({'id': request['id'], 'result': result})

    def mark(self):
        """A position in what has been received, for seen() and wait() to start from."""
        with self.cond:
            return len(self.frames)

    def seen(self, since=0, method=None, thread=None):
        with self.cond:
            frames = self.frames[since:]
        return [f for f in frames if 'method' in f and (method is None or f['method'] == method)
                and (thread is None or thread_of(f) == thread)]

    def wait(self, method, thread=None, since=0, seconds=30, where=None):
        """The first notification or server request since a mark that matches."""
        def found():
            return next((f for f in self.seen(since, method, thread) if where is None or where(f)), None)
        with self.cond:
            if not self.cond.wait_for(lambda: found() or self.closed, seconds):
                raise AssertionError(f'{self.name}: no {method} for {thread} within {seconds}s; saw '
                                     f'{[f["method"] for f in self.seen(since, thread=thread)]}')
            message = found()
            if message is None:
                raise Closed(self.closed)
        return message

    def quiet(self, method, thread=None, since=0, seconds=2):
        """Assert nothing matching arrives within seconds."""
        time.sleep(seconds)
        found = self.seen(since, method, thread)
        assert not found, f'{self.name}: unexpected {method}: {found[:1]}'

    def close(self):
        try:
            self.sock.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
        self.sock.close()


def thread_of(frame):
    params = frame.get('params') or {}
    return params.get('threadId') or (params.get('thread') or {}).get('id')


class Terminal:
    """A Codex terminal UI in a pseudoterminal. Every one spawned is closed when its workspace ends."""

    spawned = []

    def __init__(self, argv, cwd, env):
        self.output = b''
        self.exited = False
        self.lock = threading.Lock()
        self.status = None
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            # The child is a copy of this process, context managers and all. If it cannot become the
            # terminal it must end here, at once, and leave every teardown to the parent.
            try:
                os.chdir(cwd)
                os.execvpe(argv[0], argv, env)
            finally:
                os._exit(127)
        Terminal.spawned.append(self)
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack('HHHH', 50, 160, 0, 0))
        threading.Thread(target=self.read, args=(self.fd,), daemon=True).start()

    def read(self, fd):
        while True:
            try:
                data = os.read(fd, 65536)
            except OSError:
                return
            if not data:
                return
            with self.lock:
                self.output += data
            # Answer the terminal queries the UI waits on before it draws.
            try:
                if b'\x1b[6n' in data:
                    os.write(fd, b'\x1b[1;1R')
                if b'\x1b[c' in data:
                    os.write(fd, b'\x1b[?1;2c')
            except OSError:
                return

    def text(self, since=0):
        with self.lock:
            raw = self.output[since:]
        return re.sub(r'\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b[=>()][0-9A-B]?', '',
                      raw.decode(errors='replace'))

    def mark(self):
        with self.lock:
            return len(self.output)

    def type(self, text):
        if self.fd is None:
            raise OSError('the terminal is closed')
        os.write(self.fd, text.encode())

    def enter(self, text=''):
        if text:
            self.type(text)
            time.sleep(0.3)
        self.type('\r')

    def wait(self, needle, since=0, seconds=30):
        """Wait for text on the screen, compared with all whitespace removed: cursor moves stand in for spaces."""
        needle = ''.join(needle.split())
        return wait_for(lambda: needle in ''.join(self.text(since).split()), seconds, f'terminal text {needle!r}')

    def alive(self):
        if self.exited:
            return False
        try:
            pid, status = os.waitpid(self.pid, os.WNOHANG)
            if pid:
                self.exited, self.status = True, os.waitstatus_to_exitcode(status)
        except ChildProcessError:
            self.exited = True
        return not self.exited

    def close(self):
        """End the terminal's process group and close its pseudoterminal. Safe to call again.

        The group is the terminal's own: pty.fork makes the child a session leader. A daemon the terminal
        started is not in it, and is left to whoever owns the isolated home.
        """
        for sig in (signal.SIGTERM, signal.SIGKILL):
            if not self.alive():
                break
            try:
                os.killpg(self.pid, sig)
            except (ProcessLookupError, PermissionError):
                break
            deadline = time.time() + 5
            while self.alive() and time.time() < deadline:
                time.sleep(0.05)
        fd, self.fd = self.fd, None
        if fd is not None:
            try:
                os.close(fd)
            except OSError:
                pass
