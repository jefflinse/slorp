"""Slorp against real Claude Code sessions: a response shown as it is written, end to end.

Claude Code runs with a home of its own and a loopback model, so no account
is used, nothing leaves this machine, and the real home's settings, sessions
and plugins play no part. A
Slorp built from this checkout runs in the same home, sessions carry this
checkout's plugin by --plugin-dir, and everything is asserted through Slorp's
own HTTP API: an answer typed for in a terminal and one of a session started
from the page shown as far as they are written and said once when they end, a
message ahead of a tool call, an interrupted answer, a subagent's answer, and
a session without the plugin. What the model sent is compared with what the
transcript and the terminal hold, with the plugin and without.
"""

import json
from pathlib import Path
import socket
import subprocess
import time
import urllib.error
import urllib.request
import uuid

from fixture import VERSION, Model, Terminal, claude, configure, environment, wait_for, workspace

REPO = Path(__file__).resolve().parents[2]
PLUGIN = REPO/'integrations/claude-code'
# What a 'stream 8 NAME' step answers with, and what it has sent when it waits half-way, as Slorp shows them.
SENT = ''.join(Model.pieces(8))
WHOLE = SENT.strip()
HALF = ''.join(Model.pieces(8)[:4]).strip()
# In a home without an account, auto mode stops to ask before a subagent starts; manual mode does not ask.
SESSION = ['--model', 'haiku', '--permission-mode', 'manual']


def passed(text):
    print('PASS:', text, flush=True)


class Slorp:
    """A Slorp of this run's own, reached over HTTP."""

    def __init__(self, root, env):
        binary = Path(root)/'slorp'
        subprocess.run(['go', 'build', '-o', str(binary), '.'], cwd=REPO, check=True)
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            self.port = s.getsockname()[1]
        self.base = f'http://127.0.0.1:{self.port}'
        self.log = open(Path(root)/'slorp.log', 'w')
        missing = str(Path(root)/'none')
        self.proc = subprocess.Popen([str(binary), '-addr', f'127.0.0.1:{self.port}', '-data', str(Path(root)/'data'),
                                      '-claude', 'claude', '-plugin', str(PLUGIN), '-codex', '', '-opencode', missing,
                                      '-go', '', '-llm', ''],
                                     cwd=root, env=dict(env, SLORP_URL=self.base), stdout=self.log, stderr=self.log,
                                     start_new_session=True)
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

    def sessions(self):
        return self.get('/api/sessions')['sessions']

    def session(self, sid):
        return next((s for s in self.sessions() if s['id'] == sid), None)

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
        self.proc.terminate()
        try:
            self.proc.wait(10)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        self.log.close()


def texts(s):
    return [b['text'] for b in s.get('saying', [])]


def half_written(slorp, model, sid, name):
    """Wait for the answer of a 'stream 8 NAME' step to be shown by Slorp as far as it is written."""
    wait_for(lambda: model.held(name), 60, f'the model to stop half-way through {name}')
    s = slorp.until(sid, f'half of {name} to be shown', lambda s: texts(s) == [HALF])
    assert s['status'] == 'working' and HALF not in s.get('said', []) and WHOLE not in s.get('said', []), s
    return s


def written(slorp, model, sid, name):
    """See the answer of a 'stream 8 NAME' step shown as it is written, then said once."""
    half_written(slorp, model, sid, name)
    model.release(name)
    s = slorp.until(sid, f'the whole of {name}', lambda s: s['lastReply'] == WHOLE)
    assert not s.get('saying') and s['said'].count(WHOLE) == 1, s
    return s


def listed(slorp, known):
    """Wait for a session Slorp did not list before, and return its id."""
    return wait_for(lambda: [s['id'] for s in slorp.sessions() if s['agent'] == 'claude' and s['id'] not in known],
                    60, 'a new session to be listed')[0]


def transcript(env, sid):
    """The text blocks of a session's assistant entries, in order."""
    path, = (Path(env['HOME'])/'.claude/projects').glob(f'*/{sid}.jsonl')
    rows = [json.loads(line) for line in path.read_text().splitlines() if line.strip()]
    return [b['text'] for e in rows if e.get('type') == 'assistant' and not e.get('isSidechain')
            for b in e['message']['content'] if b.get('type') == 'text']


def never_saying(slorp, sid, seconds, what):
    """Watch a session for a while and fail if Slorp ever shows anything being said in it."""
    deadline = time.time() + seconds
    while True:
        s = slorp.session(sid)
        assert s is not None and not s.get('saying'), f'{what}: {json.dumps(s, indent=1)[:2000]}'
        if time.time() > deadline:
            return s
        time.sleep(0.1)


def smoke():
    with workspace() as root:
        model = Model()
        env = environment(root, model)
        version = claude(env, '--version').stdout.strip()
        assert version.startswith(VERSION + ' '), f'this smoke is for Claude Code {VERSION}, not {version}'
        work = root/'work'
        work.mkdir()
        note = work/'note.txt'
        note.write_text('The lighthouse keeper counted nine ships.\n')
        two = f'note looking first ;; read {note} ;; stream 8 '
        slorp = None
        try:
            slorp = Slorp(root, env)
            configure(env, slorp.base, work)
            assert claude(env, 'agents', '--json', '--all').stdout.strip() == '[]', 'the home is not this run\'s own'

            terminal = Terminal(['claude', *SESSION, '--plugin-dir', str(PLUGIN)], work, env)
            sid = listed(slorp, [])
            s = slorp.until(sid, 'the terminal\'s session to be idle', lambda s: s['status'] == 'idle')
            assert s['cwd'] == str(work) and s['kind'] == 'interactive' and not s.get('saying'), s
            bare = Terminal(['claude', *SESSION], work, env)
            plain = listed(slorp, [sid])
            passed('a terminal\'s session with the plugin and one without are listed')

            terminal.enter('stream 8 typed')
            s = written(slorp, model, sid, 'typed')
            assert s['said'] == [WHOLE], s
            passed('an answer to a prompt typed in a terminal is shown as it is written, and said once when it ends')

            terminal.enter(two + 'after')
            s = half_written(slorp, model, sid, 'after')
            assert s['said'] == ['looking first'], s
            model.release('after')
            s = slorp.until(sid, 'the answer after a tool call', lambda s: s['lastReply'] == WHOLE)
            assert not s.get('saying') and s['said'] == ['looking first', WHOLE], s
            passed('a message ahead of a tool call is said once while the answer after it is still being written')

            terminal.enter('stream 8 stopped')
            half_written(slorp, model, sid, 'stopped')
            terminal.type('\x1b')
            s = slorp.until(sid, 'the interrupted turn to end', lambda s: s['status'] != 'working' and not s.get('saying'))
            model.release('stopped')
            s = never_saying(slorp, sid, 7, 'a block began after the interrupted turn ended')
            assert s['said'] == [HALF] and s['lastReply'] == HALF, s
            passed('an answer interrupted half-way leaves nothing being said, and what was written of it said once')

            # A subagent runs beside its session: the session answers that it has started, and again once it ends.
            terminal.enter('spawn stream 8 child ;; say child started ;; say parent done')
            wait_for(lambda: model.held('child'), 60, 'the subagent\'s answer to stop half-way')
            slorp.until(sid, 'the session to answer while its subagent writes', lambda s: s['lastReply'] == 'child started')
            s = never_saying(slorp, sid, 3, 'a subagent\'s answer was shown as the session\'s own')
            assert s['said'] == ['child started'], s
            model.release('child')

            def ended(s):
                assert not any('piece' in text for text in texts(s) + s.get('said', [])), s
                return s.get('said') == ['child started', 'parent done'] and not s.get('saying')
            s = slorp.until(sid, 'the answer after the subagent', ended)
            assert s['lastReply'] == 'parent done', s
            passed('a subagent\'s answer passes through as it is written and is never shown as its session\'s')

            status, started = slorp.post('/api/sessions', {'agent': 'claude', 'dir': str(work), 'model': 'haiku',
                                                           'prompt': 'stream 8 started', 'requestId': str(uuid.uuid4())})
            assert status == 202, (status, started)
            new = started.get('sessionId') or listed(slorp, [sid, plain])
            s = written(slorp, model, new, 'started')
            assert s['kind'] == 'background' and s['job'], s
            passed('an answer of a session started from the page, in the background, is shown as it is written')

            bare.enter('stream 8 plain')
            wait_for(lambda: model.held('plain'), 60, 'the answer without the plugin to stop half-way')
            s = never_saying(slorp, plain, 7, 'a session without the plugin was shown saying something')
            assert not s['canReply'] and HALF not in s.get('said', []), s
            model.release('plain')
            s = slorp.until(plain, 'the answer without the plugin', lambda s: s['lastReply'] == WHOLE)
            assert not s.get('saying') and s['said'] == [WHOLE], s
            bare.enter(two + 'bare')
            wait_for(lambda: model.held('bare'), 60, 'the second answer without the plugin to stop half-way')
            model.release('bare')
            s = slorp.until(plain, 'the second answer without the plugin', lambda s: s.get('said') == ['looking first', WHOLE])
            assert not s.get('saying'), s
            passed('a session without the plugin is listed and read from its transcript as before, with nothing shown as it is written')

            with_plugin, without = transcript(env, sid), transcript(env, plain)
            assert with_plugin[:3] == [SENT, 'looking first', SENT] == without, (with_plugin, without)
            assert with_plugin[3:] == [''.join(Model.pieces(8)[:4]), 'child started', 'parent done'], with_plugin
            for screen in (terminal, bare):
                screen.wait(WHOLE)
                screen.wait('looking first')
            passed('the transcript holds what the model sent, byte for byte and the same with the plugin as without, '
                   'and both terminals show it')

            status, out = slorp.post(f'/api/sessions/{new}/stop', {})
            assert status == 204, (status, out)
            terminal.close()
            bare.close()
            wait_for(lambda: not [s for s in slorp.sessions() if s['agent'] == 'claude'], 60, 'the sessions to leave once closed')
            passed('the sessions leave Slorp once their terminals quit and the background one is stopped')
        finally:
            if slorp:
                slorp.close()
            model.close()
            (root/'model.jsonl').write_text(''.join(json.dumps(q) + '\n' for q in model.captured()))
            for row in json.loads(claude(env, 'agents', '--json', '--all').stdout or '[]'):
                if row.get('id'):
                    claude(env, 'stop', row['id'])
                    claude(env, 'rm', row['id'])


if __name__ == '__main__':
    smoke()


