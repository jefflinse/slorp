"""Slorp against a real Codex app server: what the adapter's Go tests cannot show.

A plain `codex` terminal starts the shared daemon of an isolated Codex home, a
Slorp built from this checkout connects to it beside the terminal, and
everything is driven through Slorp's own HTTP API: a session listed with what
was said, a reply, an answer shown as it is written, interrupted, and joined
half-way by a Slorp that restarted, a command allowed and one denied, a
session started from the page, stopped and reopened, a long response read
back in full, and a terminal quitting. Slorp runs with a home, data directory and Codex home of
its own; the real ones are never used, and the gate checks that the real
Codex home was left alone.
"""

import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import time
import urllib.error
import urllib.request
import uuid

from fixture import Model, Terminal, configure, environment, installed_under, own_endpoint, real_control, stop, version, wait_for, workspace

UNLOAD = 3
REPO = Path(__file__).resolve().parents[2]


def passed(text):
    print('PASS:', text, flush=True)


def squeezed(text):
    return ''.join(text.split())


def real_home():
    control = real_control().parent
    entries = []
    for entry in (sorted(control.iterdir()) if control.is_dir() else []):
        status = entry.lstat()
        entries.append((entry.name, status.st_ino, os.readlink(entry) if entry.is_symlink() else None))
    return entries, sorted(installed_under(control.parent/'packages'))


class Slorp:
    """A Slorp of this run's own, reached over HTTP."""

    def __init__(self, root, env, codex):
        binary = Path(root)/'slorp'
        subprocess.run(['go', 'build', '-o', str(binary), '.'], cwd=REPO, check=True)
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            self.port = s.getsockname()[1]
        self.base = f'http://127.0.0.1:{self.port}'
        self.log = open(Path(root)/'slorp.log', 'w')
        missing = str(Path(root)/'none')
        slorp_env = dict(env, PATH=os.environ['PATH'], XDG_CONFIG_HOME=str(Path(env['HOME'])/'.config'))
        self.proc = subprocess.Popen([str(binary), '-addr', f'127.0.0.1:{self.port}', '-data', str(Path(root)/'data'),
                                      '-codex', codex, '-claude', missing, '-opencode', missing, '-go', '', '-llm', ''],
                                     cwd=root, env=slorp_env, stdout=self.log, stderr=self.log, start_new_session=True)
        wait_for(self.up, 60, 'Slorp to listen')

    def up(self):
        try:
            self.get('/api/sessions')
            return True
        except OSError:
            return False

    def request(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method, headers={'Content-Type': 'application/json'})
        try:
            with urllib.request.urlopen(req, timeout=60) as res:
                text = res.read().decode()
                return res.status, json.loads(text) if text else None
        except urllib.error.HTTPError as err:
            return err.code, err.read().decode()

    def get(self, path):
        with urllib.request.urlopen(self.base + path, timeout=10) as res:
            return json.loads(res.read())

    def post(self, path, body):
        return self.request('POST', path, body)

    def state(self):
        return self.get('/api/sessions')

    def session(self, sid):
        return next((s for s in self.state()['sessions'] if s['id'] == sid), None)

    def codex(self):
        return [s for s in self.state()['sessions'] if s['agent'] == 'codex']

    def until(self, sid, what, ok, seconds=60):
        found = {}

        def probe():
            s = self.session(sid)
            found['s'] = s
            return s is not None and ok(s)
        try:
            wait_for(probe, seconds, what)
        except AssertionError:
            raise AssertionError(f'{what}: {json.dumps(found.get("s"), indent=1)[:3000]}')
        return found['s']

    def close(self):
        stop(self.proc)
        self.log.close()


def ready(terminal):
    terminal.wait('Ask Codex to do anything', seconds=60)


# What a 'stream 8 NAME' step answers with, and what it has sent when it waits half-way, as Slorp shows them.
WHOLE = ''.join(Model.pieces(8)).strip()
HALF = ''.join(Model.pieces(8)[:4]).strip()


def half_written(slorp, model, sid, name):
    """Wait for the answer of a 'stream 8 NAME' step to be shown by Slorp as far as it is written."""
    wait_for(lambda: model.held(name), 60, f'the model to stop half-way through {name}')
    s = slorp.until(sid, f'half of {name} to be shown', lambda s: [b['text'] for b in s.get('saying', [])] == [HALF])
    assert s['status'] == 'working' and HALF not in s.get('said', []) and WHOLE not in s.get('said', []), s
    return s


def written(slorp, model, sid, name):
    """See the answer of a 'stream 8 NAME' step shown as it is written, then said once."""
    half_written(slorp, model, sid, name)
    model.release(name)
    s = slorp.until(sid, f'the whole of {name}', lambda s: s['lastReply'] == WHOLE)
    assert not s.get('saying') and s['said'].count(WHOLE) == 1, s
    return s


def smoke(codex):
    with workspace() as root:
        env = environment(root)
        version(codex, env)
        model = Model()
        work = root/'work'
        work.mkdir()
        configure(env, model, extra=f'thread_unload_delay_secs = {UNLOAD}')
        control = Path(env['CODEX_HOME'])/'app-server-control/app-server-control.sock'
        slorp = None
        try:
            terminal = Terminal([codex], work, env)
            wait_for(control.exists, 60, 'the terminal to start its daemon')
            assert own_endpoint(root), 'the daemon socket is not this run\'s'
            ready(terminal)
            slorp = Slorp(root, env, codex)
            wait_for(lambda: slorp.state()['plugins'].get('codex', {}).get('running'), 60, 'Slorp to connect to Codex')
            plugin = slorp.state()['plugins']['codex']
            assert plugin['daemon'] == 'codex-tui' and plugin['version'] == '0.172.0', plugin
            passed('Slorp connects to the daemon a terminal started, after the terminal named it')

            terminal.enter('note warming up ;; say hello from the terminal')
            wait_for(lambda: slorp.codex(), 60, 'the terminal\'s session to be listed')
            sid = slorp.codex()[0]['id']
            s = slorp.until(sid, 'the terminal\'s answer', lambda s: s['lastReply'] == 'hello from the terminal')
            assert s['cwd'] == str(work) and s['lastPrompt'].startswith('note warming up') and 'warming up' in s.get('said', []), s
            assert s['canReply'], s
            passed('a session opened in a terminal is listed with its directory, prompt, commentary and answer')

            mark = terminal.mark()
            status, _ = slorp.post(f'/api/sessions/{sid}/reply', {'text': 'say reply from slorp'})
            assert status == 202 or status == 200 or status == 204, status
            slorp.until(sid, 'the reply\'s answer', lambda s: s['lastReply'] == 'reply from slorp')
            wait_for(lambda: 'replyfromslorp' in squeezed(terminal.text(mark)).replace('sayreplyfromslorp', ''), 30,
                     'the terminal to show the answer to the reply')
            s = slorp.session(sid)
            assert any(r['state'] == 'delivered' for r in s.get('replies', [])), s.get('replies')
            passed('a reply from the page is the session\'s next prompt, and the terminal shows its answer')

            terminal.enter('stream 8 typed')
            written(slorp, model, sid, 'typed')
            passed('an answer to a prompt typed in a terminal is shown as it is written, and said once when it ends')

            terminal.enter('stream 8 stopped')
            half_written(slorp, model, sid, 'stopped')
            terminal.type('\x1b')
            s = slorp.until(sid, 'the interrupted turn to end', lambda s: s['status'] != 'working' and not s.get('saying'))
            model.release('stopped')
            assert WHOLE not in s.get('said', []) and s['lastReply'] != WHOLE, s
            passed('an answer interrupted half-way leaves nothing being said')

            status, started = slorp.post('/api/sessions', {'agent': 'codex', 'dir': str(work), 'prompt': 'note starting ;; say started by slorp',
                                                           'requestId': str(uuid.uuid4())})
            assert status == 202, (status, started)
            new = started['sessionId']
            s = slorp.until(new, 'the started session\'s answer', lambda s: s['lastReply'] == 'started by slorp')
            assert s['job'] and s['canStop'] and s['kind'] == 'background', s
            passed('a session started from the page runs, owned by Slorp')

            slorp.post(f'/api/sessions/{new}/reply', {'text': 'stream 8 replied'})
            written(slorp, model, new, 'replied')
            passed('an answer to a reply from the page is shown as it is written')

            allowed, denied = root/'allowed', root/'denied'
            slorp.post(f'/api/sessions/{new}/reply', {'text': f'escalate touch {allowed} ;; say after allow'})
            s = slorp.until(new, 'the command prompt', lambda s: s.get('pending') and s['pending'].get('answerable'))
            assert s['pending']['tool'] == 'Bash' and str(allowed) in s['pending']['input'], s['pending']
            assert s['pending'].get('denyLabel') == 'Deny and stop the turn' and s['pending'].get('noDenyNote'), s['pending']
            status, _ = slorp.post(f"/api/permissions/{s['pending']['id']}", {'behavior': 'allow'})
            assert status == 204, status
            slorp.until(new, 'the answer after allowing', lambda s: s['lastReply'] == 'after allow' and not s.get('pending'))
            assert allowed.exists(), 'the allowed command did not run'
            passed('a command allowed from the page runs')

            slorp.post(f'/api/sessions/{new}/reply', {'text': f'escalate touch {denied} ;; say after deny'})
            s = slorp.until(new, 'the second command prompt', lambda s: s.get('pending') and s['pending'].get('answerable'))
            status, _ = slorp.post(f"/api/permissions/{s['pending']['id']}", {'behavior': 'deny', 'message': 'not that'})
            assert status == 204, status
            slorp.until(new, 'the denied turn to end', lambda s: not s.get('pending') and s['status'] != 'working', 30)
            time.sleep(1)
            assert not denied.exists(), 'a denied command ran'
            passed('a command denied from the page does not run')

            big = 'x' * 40000
            slorp.post(f'/api/sessions/{new}/reply', {'text': 'big 40000'})
            slorp.until(new, 'the long answer', lambda s: s['lastReply'].endswith('x' * 100) and len(s['lastReply']) < 40000)
            read = slorp.get(f'/api/sessions/{new}/response')
            assert read['whole'] and read['text'] == big, (read.get('whole'), len(read.get('text', '')), read.get('why'))
            passed('a response longer than Slorp keeps is read back whole from the session\'s record')

            slorp.post(f'/api/sessions/{new}/reply', {'text': 'spawn say child report ;; wait ;; say parent done'})
            s = slorp.until(new, 'the subagent to finish', lambda s: s['lastReply'] == 'parent done' and len(s.get('subagents', [])) == 1
                            and s['subagents'][0].get('done'))
            child = s['subagents'][0]
            assert child['depth'] == 1 and child['status'] == 'completed', child
            report = slorp.get(f"/api/sessions/{new}/subagents/{child['id']}")
            assert report['prompt'] == 'say child report' and report['report'] == 'child report' and report['handed'], report
            passed('a subagent shows under its session, and what it was asked and reported is kept')

            status, history = slorp.post(f'/api/sessions/{new}/exchanges', {'more': 20})
            assert status == 200, (status, history)
            prompts = [x['prompt'] for x in history['exchanges']]
            assert 'note starting ;; say started by slorp' in prompts and any(x['reply'] == 'started by slorp' for x in history['exchanges']), history
            assert history['head'], history
            passed('earlier exchanges are read from the session\'s record, each prompt with its answer')

            options = slorp.get('/api/agents/codex/launch-options?dir=~')
            assert isinstance(options['models'], list) and options['agents'] == [], options
            passed(f"Codex's launch options are read for the start dialog: {len(options['models'])} models")

            status, out = slorp.post(f'/api/sessions/{new}/stop', {})
            assert status == 204, (status, out)
            wait_for(lambda: slorp.session(new) is None, 30, 'the stopped session to close')
            status, refused = slorp.post(f'/api/archive/{new}/resume', {'requestId': str(uuid.uuid4())})
            assert status == 409 and 'still closing' in str(refused), (status, refused)
            passed('Stop releases a session, and Reopen is refused while Codex is still closing it')

            def reopen():
                status, out = slorp.post(f'/api/archive/{new}/resume', {'prompt': 'say reopened', 'requestId': str(uuid.uuid4())})
                return status == 202
            wait_for(reopen, UNLOAD + 30, 'the stopped session to be reopenable')
            slorp.until(new, 'the reopened session\'s answer', lambda s: s['lastReply'] == 'reopened' and s['job'])
            passed('a closed session reopens from the page and answers its prompt')

            terminal.enter('stream 8 joined')
            half_written(slorp, model, sid, 'joined')
            slorp.close()
            slorp = Slorp(root, env, codex)
            s = slorp.until(sid, 'the session to be listed by a Slorp started half-way through its answer', lambda s: s['status'] == 'working')
            time.sleep(2)
            s = slorp.session(sid)
            assert not s.get('saying') and WHOLE not in s.get('said', []) and HALF not in s.get('said', []), s
            model.release('joined')
            s = slorp.until(sid, 'the answer joined half-way', lambda s: s['lastReply'] == WHOLE)
            assert not s.get('saying'), s
            passed('an answer Slorp joined half-way is not shown in part, and is said whole when it ends')

            terminal.close()
            wait_for(lambda: slorp.session(sid) is None, UNLOAD + 30, 'the terminal\'s session to leave once it quit')
            passed('a session whose terminal quit leaves Slorp once Codex unloads it')
        finally:
            if slorp:
                slorp.close()
            model.close()


def main():
    codex = shutil.which('codex')
    assert codex, 'codex is not on PATH'
    before = real_home()
    smoke(codex)
    assert real_home() == before, (before, real_home())
    passed('the real Codex home\'s daemon, socket and processes were not touched')


if __name__ == '__main__':
    main()
