"""OpenCode messages shown by Slorp as they are written; loopback models only.

A Slorp built from this checkout, real OpenCode 2.4.1 and the text gate's
models, which stop half-way through an answer until released. Everything is
read from Slorp's own /api/sessions: a terminal's session and one Slorp
started show half an answer while its model is held and then say it once; a
message of two text parts is never shown twice; a plugin reloaded mid-message
leaves nothing behind, nor does an answer interrupted half-way; and a Slorp
without the route is asked once.
"""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
from pathlib import Path
import shutil
import subprocess
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

from smoke import environment, model_config, native, port, request, server, stop, terminal, version, wait_for, workspace


def text_smoke():
    spec = importlib.util.spec_from_file_location('text_smoke', Path(__file__).with_name('text-smoke.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


gate = text_smoke()
# What the models answer with, and what they have sent when they wait, as Slorp shows them.
HALF, WHOLE = ''.join(gate.HEAD).strip(), ''.join(gate.HEAD + gate.TAIL).strip()
FIRST, SECOND = (''.join(block).strip() for block in gate.BLOCKS)
SECOND_HALF = ''.join(gate.BLOCKS[1][:3]).strip()
# Longer than the plugin goes between two polls, each of which tells Slorp again what is still being said.
POLL = 2.5


class Watch(threading.Thread):
    """Reads one session from Slorp over and over, keeping every reading that differs from the one before."""

    def __init__(self, slorp, sid):
        super().__init__(daemon=True)
        self.slorp, self.sid, self.seen, self.done = slorp, sid, [], threading.Event()
        self.start()

    def run(self):
        while not self.done.is_set():
            self.read()
            time.sleep(.01)
        self.read()

    def read(self):
        try:
            s = next((s for s in request(self.slorp, '/api/sessions')['sessions'] if s['id'] == self.sid), None)
        except (OSError, AssertionError):
            return
        reading = (s.get('said', []), [b['text'] for b in s.get('saying', [])]) if s else None
        if reading and (not self.seen or self.seen[-1] != reading):
            self.seen.append(reading)

    def stop(self):
        """Take a last reading and return them all."""
        self.done.set()
        self.join()
        return self.seen

    def once(self, text):
        """Stop reading, and check text was shown being written and then said, never in both nor in neither."""
        self.stop()
        said = [any(text in entry for entry in said) for said, _ in self.seen]
        saying = [any(text.startswith(block) for block in saying) for _, saying in self.seen]
        assert True in saying, ('never shown as it was written', text, self.seen)
        begun = saying.index(True)
        assert all(a != b for a, b in zip(said[begun:], saying[begun:])) and said[-1], (text, self.seen[begun:])


class Routeless(ThreadingHTTPServer):
    """Stands before a Slorp as one that has no route for what is being said, and counts what is asked of it."""
    daemon_threads = True

    def __init__(self, slorp):
        super().__init__(('127.0.0.1', 0), RoutelessHandler)
        self.slorp, self.asked = slorp, 0
        threading.Thread(target=self.serve_forever, daemon=True).start()


class RoutelessHandler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get('Content-Length', '0')))
        if self.path == '/api/bridge/say':
            self.server.asked += 1
            self.send_error(404)
            return
        headers = {key: value for key, value in self.headers.items() if key.lower() in ('content-type', 'x-slorp-run')}
        try:
            with urllib.request.urlopen(urllib.request.Request(self.server.slorp + self.path, data=body, headers=headers), timeout=60) as response:
                status, answer = response.status, response.read()
        except urllib.error.HTTPError as error:
            status, answer = error.code, error.read()
        try:
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(answer)))
            self.end_headers()
            self.wfile.write(answer)
        except (BrokenPipeError, ConnectionResetError):
            pass


def main():
    executable = shutil.which('opencode')
    assert executable, 'OpenCode 2.4.1 must be installed'
    repo = Path(__file__).resolve().parents[2]
    with workspace() as temporary:
        root = Path(temporary).resolve()
        env = environment(root)
        version(executable, root, env)
        binary = root/'slorp'
        subprocess.run(['go', 'build', '-o', str(binary), '.'], cwd=repo, check=True)
        model = gate.Model()
        url = f'http://127.0.0.1:{model.server_port}'
        config = model_config(url)
        config['policies'].append({'action': 'provider.use', 'resource': 'blocks', 'effect': 'allow'})
        config['providers']['blocks'] = {'name': 'Loopback blocks fixture',
            'package': '@opencode/ai/providers/anthropic-compatible',
            'settings': {'baseURL': url + '/v1', 'apiKey': 'fixture-only'},
            'models': {'fixture': {'name': 'Fixture', 'limit': {'context': 32000, 'output': 1000}}}}
        config['permissions'] = [{'action': '*', 'resource': '*', 'effect': 'allow'}]
        (root/'config/opencode/opencode.json').write_text(json.dumps(config))
        slorp = f'http://127.0.0.1:{port()}'
        processes, routeless = [], None
        log = open(root/'processes.log', 'w')

        def service(command, env=env):
            proc = subprocess.Popen(command, cwd=root, env=env, stdout=log, stderr=log, start_new_session=True)
            processes.append(proc)
            return proc

        def shown(sid):
            return next((s for s in request(slorp, '/api/sessions')['sessions'] if s['id'] == sid), None)

        def until(sid, what, ok, seconds=60):
            found = {}

            def probe():
                found['s'] = shown(sid)
                return found['s'] is not None and ok(found['s'])
            try:
                wait_for(probe, seconds)
            except AssertionError:
                raise AssertionError(f'{what}: {json.dumps(found.get("s"), indent=1)[:3000]}') from None
            return found['s']

        def blocks(s):
            return [b['text'] for b in s.get('saying', [])]

        def half_written(sid, said=()):
            """Wait for Slorp to show the half of an answer its held model has written, and none of it as said."""
            assert model.held.wait(60), 'The model was never asked'
            until(sid, 'half of the answer to be shown', lambda s: blocks(s) == [HALF])
            time.sleep(POLL)
            s = shown(sid)
            assert blocks(s) == [HALF] and s['status'] == 'working' and s.get('said', []) == list(said), s

        def written(sid, prompt, said=()):
            """Prompt for an answer and see Slorp show it as it is written, then say it once."""
            watch = Watch(slorp, sid)
            prompt()
            half_written(sid, said)
            model.release.set()
            s = until(sid, 'the whole answer', lambda s: s['lastReply'] == WHOLE and s['status'] == 'idle')
            assert not s.get('saying') and s['said'] == [*said, WHOLE], s
            watch.once(WHOLE)

        def reply(sid):
            return lambda: request(slorp, f'/api/sessions/{sid}/reply', {'text': gate.HOLD})

        try:
            service([str(binary), '-addr', slorp.removeprefix('http://'), '-data', str(root/'slorp-data'),
                     '-claude', str(root/'no-claude'), '-codex', '', '-opencode', executable, '-go', '', '-llm', ''])
            wait_for(lambda: request(slorp, '/api/sessions').get('plugins', {}).get('opencode'))
            request(slorp, '/api/plugins/opencode', {}, timeout=120)
            plugin = request(slorp, '/api/sessions')['plugins']['opencode']
            assert plugin['installed'] and plugin['version'] == '0.9.0', plugin

            with server(executable, root, env) as base:
                sid = native(base, '/api/session', {'title': 'Terminal', 'location': {'directory': str(root)}})['id']
            tui = terminal([executable, '--standalone', '--session', sid], root, env)
            processes.append(tui)
            until(sid, 'the terminal session to be listed', lambda s: s['canReply'])
            written(sid, reply(sid))
            written(sid, reply(sid))
            stop(tui)
            wait_for(lambda: shown(sid) is None, seconds=40)
            print('PASS: a terminal session\'s answer is shown as it is written, half of it while its model is held, '
                  'then said once, and at no reading in both or in neither', flush=True)

            started = request(slorp, '/api/sessions', {'agent': 'opencode', 'dir': str(root), 'prompt': gate.HOLD,
                              'name': 'Started by Slorp', 'model': 'mock/fixture', 'requestId': str(uuid.uuid4())})
            sid = started['sessionId']
            half_written(sid)
            model.release.set()
            s = until(sid, 'the first answer', lambda s: s['lastReply'] == WHOLE and s['status'] == 'idle' and s['canReply'])
            assert not s.get('saying') and s['said'] == [WHOLE], s
            written(sid, reply(sid))
            request(slorp, f'/api/sessions/{sid}/stop', {})
            wait_for(lambda: shown(sid) is None, seconds=40)
            print('PASS: a session Slorp started shows its first answer and its next as they are written', flush=True)

            location = '?' + urllib.parse.urlencode({'location[directory]': str(root)})
            create = lambda title, provider: native(base, '/api/session', {'title': title,
                'location': {'directory': str(root)}, 'model': {'providerID': provider, 'id': 'fixture'}})['id']
            ask = lambda sid: lambda: native(base, f'/api/session/{sid}/prompt', {'text': gate.HOLD})
            with server(executable, root, env, plugin=plugin['path']) as base:
                sid = create('Two parts', 'blocks')
                first, second = Watch(slorp, sid), Watch(slorp, sid)
                ask(sid)()
                assert model.held.wait(60), 'The blocks model was never asked'
                until(sid, 'the first part said and half of the second shown',
                      lambda s: s.get('said') == [FIRST] and blocks(s) == [SECOND_HALF])
                time.sleep(POLL)
                s = shown(sid)
                assert s.get('said') == [FIRST] and blocks(s) == [SECOND_HALF] and s['status'] == 'working', s
                model.release.set()
                s = until(sid, 'both parts said', lambda s: s['lastReply'] == FIRST + '\n\n' + SECOND and s['status'] == 'idle')
                assert not s.get('saying') and s['said'] == [FIRST + '\n\n' + SECOND], s
                first.once(FIRST)
                second.once(SECOND)
                print('PASS: a message of two text parts is shown part by part: the first said while the second is '
                      'written, and neither ever twice', flush=True)

                sid = create('Reloaded', 'mock')
                ask(sid)()
                half_written(sid)
                native(base, '/api/location/reload' + location, {})
                s = until(sid, 'the reloaded plugin to leave nothing being said', lambda s: not s.get('saying'))
                assert not s.get('said'), s
                model.release.set()
                s = until(sid, 'the whole answer after the reload', lambda s: s['lastReply'] == WHOLE and s['status'] == 'idle')
                assert not s.get('saying') and s['said'] == [WHOLE], s
                written(sid, ask(sid))
                print('PASS: a plugin reloaded mid-message leaves nothing being said, the message is said once when '
                      'it ends, and the next is shown as it is written', flush=True)

                sid = create('Interrupted', 'mock')
                watch = Watch(slorp, sid)
                ask(sid)()
                half_written(sid)
                native(base, f'/api/session/{sid}/interrupt', {})
                s = until(sid, 'the interrupted turn to end', lambda s: s['status'] == 'idle' and not s.get('saying'))
                assert s['said'] == [HALF] and s['lastReply'] == HALF, s
                model.release.set()
                watch.once(HALF)
                print('PASS: an interrupted answer leaves nothing being said, and what was written of it is said once', flush=True)

            routeless = Routeless(slorp)
            elsewhere = dict(env, SLORP_URL=f'http://127.0.0.1:{routeless.server_port}')
            with server(executable, root, elsewhere, plugin=plugin['path']) as base:
                sid = create('No route', 'mock')
                for turn in (1, 2):
                    watch = Watch(slorp, sid)
                    native(base, f'/api/session/{sid}/prompt', {'text': f'text-smoke: write it all, turn {turn}'})
                    s = until(sid, 'the answer without the route', lambda s: s['lastReply'] == WHOLE and s['status'] == 'idle')
                    assert not any(saying for _, saying in watch.stop()) and s['said'] == [WHOLE], watch.seen
                    assert routeless.asked == 1, routeless.asked
                print('PASS: a Slorp without the route is asked once and no more, and still shows each message when '
                      'it is complete', flush=True)
        except BaseException:
            log.flush()
            print('=== Process logs (last 40 lines) ===\n' + '\n'.join((root/'processes.log').read_text().splitlines()[-40:]), flush=True)
            raise
        finally:
            for proc in reversed(processes):
                stop(proc)
            if routeless:
                routeless.shutdown()
                routeless.server_close()
            model.close()
            log.close()


if __name__ == '__main__':
    main()
