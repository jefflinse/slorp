"""OpenCode 2.4.1 text-streaming contract gate, independent of the Slorp build.

A probe plugin records what its own event subscription hears while loopback
models write their answers in pieces; no paid model calls.
"""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import shutil
import threading
import time

from smoke import environment, model_config, native, server, version, wait_for, workspace


HEAD = [f'head{n} ' for n in range(6)]
TAIL = [f'tail{n} 界 ' for n in range(6)]
BLOCKS = [[f'first{n} ' for n in range(6)], [f'second{n} ' for n in range(6)]]
HOLD, TOOL = 'text-smoke: hold half-way', 'text-smoke: call a tool'
GAP = .1

PROBE = """
import { appendFileSync } from 'node:fs'
export default { id: 'slorp.text-smoke', setup(ctx, options = ctx.options) {
  const stopped = new AbortController()
  void (async () => {
    for await (const event of ctx.event.subscribe({ signal: stopped.signal }))
      appendFileSync(options.out, JSON.stringify(event) + '\\n')
  })().catch(error => appendFileSync(options.out, JSON.stringify({ type: 'probe.failed', error: String(error) }) + '\\n'))
  return () => stopped.abort()
} }
"""


class Model(ThreadingHTTPServer):
    """Loopback models that write in pieces: chat completions, and Anthropic messages of two text blocks."""
    daemon_threads = True

    def __init__(self):
        super().__init__(('127.0.0.1', 0), ModelHandler)
        self.held, self.release = threading.Event(), threading.Event()
        threading.Thread(target=self.serve_forever, daemon=True).start()

    def hold(self):
        self.held.set()
        assert self.release.wait(60), 'The held model was never released'
        self.held.clear()
        self.release.clear()

    def close(self):
        self.release.set()
        self.shutdown()
        self.server_close()


class ModelHandler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get('Content-Length', '0'))))
        prompt = json.dumps([m for m in body['messages'] if m['role'] == 'user'][-1:])
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        try:
            if self.path == '/v1/chat/completions':
                self.completions(body, prompt)
            elif self.path == '/v1/messages':
                self.messages(body, prompt)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def send(self, data, event=None):
        self.wfile.write(((f'event: {event}\n' if event else '') + 'data: ' + json.dumps(data) + '\n\n').encode())
        self.wfile.flush()

    def completions(self, body, prompt):
        def chunk(delta=None, finish=None, **extra):
            self.send(dict({'id': 'chatcmpl-text', 'object': 'chat.completion.chunk', 'created': int(time.time()),
                            'model': body.get('model', 'fixture'),
                            'choices': [] if delta is None else [{'index': 0, 'delta': delta, 'finish_reason': finish}]},
                           **extra))
        called = any(m.get('tool_calls') for m in body['messages'] if m['role'] == 'assistant')
        chunk({'role': 'assistant', 'content': ''})
        for pieces in (HEAD, TAIL):
            for piece in pieces:
                time.sleep(GAP)
                chunk({'content': piece})
            if pieces is HEAD and HOLD in prompt:
                self.server.hold()
        if TOOL in prompt and not called:
            chunk({'tool_calls': [{'index': 0, 'id': 'call_text', 'type': 'function', 'function': {
                'name': 'glob', 'arguments': json.dumps({'pattern': '*.none'})}}]})
            chunk({}, 'tool_calls')
        else:
            chunk({}, 'stop')
        chunk(usage={'prompt_tokens': 12, 'completion_tokens': 3, 'total_tokens': 15})
        self.wfile.write(b'data: [DONE]\n\n')
        self.wfile.flush()

    def messages(self, body, prompt):
        def event(name, **data):
            self.send(dict(data, type=name), name)
        event('message_start', message={'id': 'msg_text', 'type': 'message', 'role': 'assistant',
              'model': body.get('model', 'fixture'), 'content': [], 'stop_reason': None, 'stop_sequence': None,
              'usage': {'input_tokens': 12, 'output_tokens': 1}})
        for index, pieces in enumerate(BLOCKS):
            event('content_block_start', index=index, content_block={'type': 'text', 'text': ''})
            for at, piece in enumerate(pieces):
                time.sleep(GAP)
                event('content_block_delta', index=index, delta={'type': 'text_delta', 'text': piece})
                if index == 1 and at == 2 and HOLD in prompt:
                    self.server.hold()
            event('content_block_stop', index=index)
        event('message_delta', delta={'stop_reason': 'end_turn', 'stop_sequence': None}, usage={'output_tokens': 3})
        event('message_stop')


def main():
    executable = shutil.which('opencode')
    assert executable, 'OpenCode 2.4.1 must be installed'
    with workspace() as temporary:
        root = Path(temporary).resolve()
        env = environment(root)
        version(executable, root, env)
        model = Model()
        url = f'http://127.0.0.1:{model.server_port}'
        probe, out = root/'probe', root/'events.jsonl'
        probe.mkdir()
        (probe/'package.json').write_text(json.dumps({'name': 'slorp-text-smoke', 'type': 'module', 'main': 'index.js'}))
        (probe/'index.js').write_text(PROBE)
        config = model_config(url)
        config['policies'].append({'action': 'provider.use', 'resource': 'blocks', 'effect': 'allow'})
        config['providers']['blocks'] = {'name': 'Loopback blocks fixture',
            'package': '@opencode/ai/providers/anthropic-compatible',
            'settings': {'baseURL': url + '/v1', 'apiKey': 'fixture-only'},
            'models': {'fixture': {'name': 'Fixture', 'limit': {'context': 32000, 'output': 1000}}}}
        config['permissions'] = [{'action': '*', 'resource': '*', 'effect': 'allow'}]
        config['plugins'] = [{'package': str(probe), 'options': {'out': str(out)}}]
        (root/'config/opencode/opencode.json').write_text(json.dumps(config))

        def heard(sid, *kinds):
            if not out.exists():
                return []
            events = [json.loads(line) for line in out.read_text().splitlines()]
            assert not any(e['type'] == 'probe.failed' for e in events), events
            return [e for e in events if e.get('data', {}).get('sessionID') == sid and
                    (not kinds or e['type'].removeprefix('session.') in kinds)]

        def text(sid, kind, message=None, ordinal=0):
            return [e for e in heard(sid, 'text.' + kind) if e['data']['ordinal'] == ordinal and
                    message in (None, e['data']['assistantMessageID'])]

        def written(sid, message=None, ordinal=0):
            return ''.join(e['data']['delta'] for e in text(sid, 'delta', message, ordinal))

        def part(sid, message, ordinal, expected):
            """Check one finished text part: a started and an ended event around deltas that join to its text."""
            started, deltas, ended = (text(sid, kind, message, ordinal) for kind in ('started', 'delta', 'ended'))
            assert len(started) == 1 and len(ended) == 1 and len(deltas) >= 2, (started, deltas, ended)
            identity = {'sessionID': sid, 'assistantMessageID': message, 'ordinal': ordinal}
            assert started[0]['data'] == identity, started
            assert all(e['data'] == dict(identity, delta=e['data']['delta']) and e['data']['delta'] for e in deltas), deltas
            assert {k: v for k, v in ended[0]['data'].items() if k != 'native'} == dict(identity, text=expected), ended
            assert written(sid, message, ordinal) == expected, deltas
            order = [e['id'] for e in heard(sid, 'text.started', 'text.delta', 'text.ended')
                     if e['data']['assistantMessageID'] == message and e['data']['ordinal'] == ordinal]
            assert order == [started[0]['id'], *(e['id'] for e in deltas), ended[0]['id']], order
            assert len(set(order)) == len(order) and all(e['id'].startswith('evt_') for e in deltas), order
            assert all('durable' not in e for e in deltas) and 'durable' in started[0] and 'durable' in ended[0], order

        def assistants(sid):
            return [m for m in native(base, f'/api/session/{sid}/message?order=asc&limit=100') if m['type'] == 'assistant']

        def prompt(sid, words):
            turns = len(heard(sid, 'execution.succeeded'))
            native(base, f'/api/session/{sid}/prompt', {'text': words})
            return lambda: wait_for(lambda: len(heard(sid, 'execution.succeeded')) > turns, seconds=60)

        whole = ''.join(HEAD + TAIL)
        try:
            with server(executable, root, env) as base:
                create = lambda title, provider: native(base, '/api/session', {'title': title,
                    'location': {'directory': str(root)}, 'model': {'providerID': provider, 'id': 'fixture'}})['id']

                sid = create('Text fixture', 'mock')
                finished = prompt(sid, HOLD)
                assert model.held.wait(60), 'The model was never asked'
                wait_for(lambda: written(sid) == ''.join(HEAD))
                assert len(text(sid, 'started')) == 1 and not text(sid, 'ended'), heard(sid)
                message = text(sid, 'started')[0]['data']['assistantMessageID']
                unfinished = assistants(sid)
                assert [(m['id'], m['content'], 'completed' in m['time']) for m in unfinished] == [
                    (message, [{'type': 'text', 'text': ''}], False)], unfinished
                model.release.set()
                finished()
                part(sid, message, 0, whole)
                assert [m['content'] for m in assistants(sid)] == [[{'type': 'text', 'text': whole}]], assistants(sid)
                print('PASS: a plugin subscription hears a text part start, grow while its model is held half-way, and end '
                      'with the joined text; a transcript read of the unfinished part holds no text', flush=True)

                prompt(sid, TOOL)()
                messages = [e['data']['assistantMessageID'] for e in text(sid, 'started')][1:]
                assert len(messages) == 2 and len(set(messages)) == 2, heard(sid, 'text.started')
                for id in messages:
                    part(sid, id, 0, whole)
                kinds = [e['type'].removeprefix('session.') for e in heard(sid) if e['type'] != 'session.text.delta'
                         and e['data'].get('assistantMessageID') == messages[0]]
                assert kinds.index('tool.called') < kinds.index('text.ended') < kinds.index('step.ended'), kinds
                assert not text(sid, 'started', ordinal=1), heard(sid, 'text.started')
                print('PASS: text written after a tool call belongs to a new assistant message, again at ordinal 0', flush=True)

                sid = create('Blocks fixture', 'blocks')
                finished = prompt(sid, HOLD)
                assert model.held.wait(60), 'The blocks model was never asked'
                wait_for(lambda: written(sid, ordinal=1) == ''.join(BLOCKS[1][:3]))
                message = text(sid, 'started')[0]['data']['assistantMessageID']
                first = ''.join(BLOCKS[0])
                part(sid, message, 0, first)
                assert len(text(sid, 'started', message, 1)) == 1 and not text(sid, 'ended', message, 1), heard(sid)
                unfinished = assistants(sid)
                assert [(m['id'], m['content'], 'completed' in m['time']) for m in unfinished] == [
                    (message, [{'type': 'text', 'text': first}, {'type': 'text', 'text': ''}], False)], unfinished
                model.release.set()
                finished()
                second = ''.join(BLOCKS[1])
                part(sid, message, 1, second)
                ids = [e['id'] for e in heard(sid, 'text.started', 'text.ended')]
                assert ids == [e[0]['id'] for e in (text(sid, 'started', message, 0), text(sid, 'ended', message, 0),
                                                    text(sid, 'started', message, 1), text(sid, 'ended', message, 1))], ids
                assert [m['content'] for m in assistants(sid)] == [
                    [{'type': 'text', 'text': first}, {'type': 'text', 'text': second}]], assistants(sid)
                print('PASS: a message of two text parts is heard as ordinals 0 and 1 of one assistant message, '
                      'the first ended before the second starts', flush=True)
        except BaseException:
            print('Probe events:', out if out.exists() else 'none', flush=True)
            raise
        finally:
            model.close()


if __name__ == '__main__':
    main()
