"""Claude Code turn gate: whether a turn's end, and its answer, can be tied to the message Slorp delivered.

Claude Code runs with a home of its own and a loopback model, so no account is used, nothing leaves this
machine, and the real home's settings, sessions and plugins play no part. A Slorp built from this checkout
runs in that home and starts every session itself, with POST /api/sessions as the page does, carrying this
checkout's plugin by --plugin-dir. The Claude Code it runs is a wrapper that adds a probe plugin, by a second
--plugin-dir and installed nowhere, to each `claude --bg` and changes nothing else. The probe posts what
`session.start`, `prompt.submit`, `turn.start`, `turn.complete`, `session.compact`, `session.stop`,
`session.end` and the classic UserPromptSubmit, PermissionRequest and PostToolUse carry to a loopback
listener. Replies go through POST /api/sessions/{id}/reply. One session
is started by the wrapper directly, with Slorp's arguments, to see a first prompt Slorp has not trimmed.

It relies on, and asserts:

- U1: after a turn ends the roster row reads status idle and state working, and a reply queued then is
  delivered and begins a turn of its own, as many times as one is sent;
- U2: a reply comes back as the text of the `turn.start` it began byte for byte, whatever space, blank
  lines, CRLFs, non-ASCII, `#` or `!` it holds, and a first prompt likewise once POST /api/sessions has
  trimmed the space round it, which Claude Code itself keeps; LastPrompt settles to the trimmed head of
  8,000 runes; a reply beginning with `/`, after space too, is never delivered and is acknowledged
  dropped with what Claude Code said, and a first prompt `/x` runs as a command;
- U3 and U5: `turn.start` and `turn.complete` carry one turnId for every turn, the first prompt's
  included; `reason` and `answer` for an answer, a tool call then an answer, an empty response, a tool
  call then an empty response, an API error, a refusal and an interrupt; Slorp's Stop ends the session
  with no `turn.complete`; a reply never joins a running turn, and a prompt typed into one from an
  attached terminal joins it with no `turn.start` of its own;
- what Slorp files of how each turn ended, read from GET /api/sessions: each turn a reply began names
  that reply alone and ends `answered`, `failed` or `refused` as its `reason` says; the first turn of a
  session Slorp started names none; a turn typed into is `joined`; an Esc is `interrupted`;
- U6: a first prompt of 200,000 bytes starts its session and reaches the model whole (run on macOS only;
  Linux caps one argument at 128 KiB);
- U7: a session keeps its id across every turn and across a compaction;
- G1: with the user's settings asking, a background session's Write in its directory stops at a permission
  prompt, and with `--permission-mode acceptEdits`, or started by POST /api/sessions with `permissionMode`
  `acceptEdits`, it is made with nothing asked, the hooks naming the mode;
- G3: a session reopened with `--bg --resume`, listed or removed from the roster, keeps that mode.

The home's settings cap Claude Code's retries of a failed request at one, so a 5xx ends its turn at once.
At the end every session is stopped and removed, and the home's daemon is waited for until it exits.
`--trace` prints every probe event and Slorp's reading of each session in order; SLORP_SMOKE_KEEP=1 keeps
the run's files; `--only` runs the scenarios named.
"""

import argparse
import json
import os
from pathlib import Path
import platform
import shutil
import socket
import subprocess
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import urllib.error
import urllib.request
import uuid

from fixture import VERSION, Model, Terminal, claude, configure, environment, wait_for, workspace

REPO = Path(__file__).resolve().parents[2]
PLUGIN = REPO/'integrations/claude-code'
LINE = 'Línea {n}:\tel farero contó nueve barcos — 灯台守は九隻の船を数えた 🚢 naïve café\n'
# A message of over 8,000 runes, of many lines with blank ones between, tabs and characters past ASCII.
BODY = ''.join(LINE.format(n=n) + ('\n' if n % 3 == 0 else '') for n in range(160))
HALF = ''.join(Model.pieces(8)[:4]).strip()
START_LIMIT = 200_000
# Slorp's word for how a turn ended, by Claude Code's reason.
OUTCOMES = {'answer': 'answered', 'aborted': 'interrupted', 'refusal': 'refused', 'error': 'failed'}

PROBE = r"""
const BASE = '__BASE__'
let sending: Promise<unknown> = Promise.resolve()

function note($: any, ev: string, fields: object = {}) {
  const at = Date.now()
  const id = $.session.id().catch(() => '')
  sending = sending.then(async () => {
    const body = JSON.stringify([{ ev, at, sessionId: await id, ...fields }])
    await $.http.fetch(BASE + '/events', { method: 'POST', headers: { 'content-type': 'application/json' }, body }).catch(() => {})
  })
  return sending
}

export const register = (on: any) => {
  on('session.start', ($: any, e: any, next: any) => {
    note($, 'session.start', { isInteractive: e.isInteractive })
    return next(e)
  })
  on('prompt.submit', ($: any, e: any, next: any) => {
    note($, 'prompt.submit', { text: e.text, turnId: e.turnId ?? null, origin: e.origin ?? null, command: e.command ?? null })
    return next(e)
  })
  on('turn.start', ($: any, e: any, next: any) => {
    note($, 'turn.start', { turnId: e.turnId, agentId: e.agentId ?? null, text: e.text })
    return next(e)
  })
  on('turn.complete', ($: any, e: any, next: any) => {
    note($, 'turn.complete', { turnId: e.turnId, agentId: e.agentId ?? null, reason: e.reason, isAborted: e.isAborted, answer: e.answer, refusal: e.refusal ?? null })
    return next(e)
  })
  on('session.compact', ($: any, e: any, next: any) => {
    note($, 'session.compact', { trigger: e.trigger, agentId: e.agentId ?? null })
    return next(e)
  })
  on('session.stop', ($: any, e: any, next: any) => {
    note($, 'session.stop', { isTurnRunning: e.isTurnRunning })
    return next(e)
  })
  on('session.end', async ($: any, e: any, next: any) => {
    await note($, 'session.end', { reason: e.reason, ended: e.sessionId })
    return next(e)
  })
  on('classic.UserPromptSubmit', ($: any, e: any, next: any) => {
    note($, 'classic.UserPromptSubmit', { mode: e.permission_mode ?? null })
    return next(e)
  })
  on('classic.PermissionRequest', ($: any, e: any, next: any) => {
    note($, 'classic.PermissionRequest', { tool: e.tool_name, mode: e.permission_mode ?? null, agentId: e.agent_id ?? null })
    return next(e)
  })
  on('classic.PostToolUse', ($: any, e: any, next: any) => {
    note($, 'classic.PostToolUse', { tool: e.tool_name, mode: e.permission_mode ?? null, agentId: e.agent_id ?? null })
    return next(e)
  })
}
"""


def passed(text):
    print('PASS:', text, flush=True)


def seen(text):
    print('SEEN:', text, flush=True)


def head(text, n=8000):
    """internal/claude's head: a prompt as Slorp reads it from a transcript."""
    runes = text.strip()
    return runes if len(runes) <= n else runes[:n] + '…'


def parted(got, want):
    """Where two texts part, for an assertion's message."""
    at = next((i for i, (a, b) in enumerate(zip(got, want)) if a != b), min(len(got), len(want)))
    return f'{len(got)} runes where {len(want)} were sent, parting at {at}: {got[max(0, at - 20):at + 20]!r} for {want[max(0, at - 20):at + 20]!r}'


class Recorder:
    """The listener the probe posts to. An event's `at` is the probe's clock, in milliseconds."""

    def __init__(self):
        self.events, self.lock = [], threading.Lock()
        recorder = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                batch = json.loads(self.rfile.read(int(self.headers.get('content-length', 0))))
                with recorder.lock:
                    recorder.events += batch
                self.send_response(204)
                self.send_header('content-length', '0')
                self.end_headers()

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.server.daemon_threads = True
        self.url = f'http://127.0.0.1:{self.server.server_address[1]}'
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def mark(self):
        with self.lock:
            return len(self.events)

    def all(self, ev=None, since=0, **fields):
        with self.lock:
            events = self.events[since:]
        return [e for e in events if (ev is None or e['ev'] == ev) and all(e.get(k) == v for k, v in fields.items())]

    def wait(self, ev, since=0, seconds=30, **fields):
        return wait_for(lambda: self.all(ev, since, **fields), seconds, f'{ev} {fields}')[0]

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class Slorp:
    """A Slorp of this run's own, reached over HTTP, running bin as Claude Code."""

    def __init__(self, root, env, bin):
        binary = Path(root)/'slorp'
        subprocess.run(['go', 'build', '-o', str(binary), '.'], cwd=REPO, check=True)
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            self.port = s.getsockname()[1]
        self.base = f'http://127.0.0.1:{self.port}'
        self.log = open(Path(root)/'slorp.log', 'w')
        missing = str(Path(root)/'none')
        self.proc = subprocess.Popen([str(binary), '-addr', f'127.0.0.1:{self.port}', '-data', str(Path(root)/'data'),
                                      '-claude', str(bin), '-plugin', str(PLUGIN), '-codex', '', '-opencode', missing,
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

    def post(self, path, body):
        req = urllib.request.Request(self.base + path, data=json.dumps(body).encode(), method='POST',
                                     headers={'Content-Type': 'application/json'})
        try:
            with urllib.request.urlopen(req, timeout=60) as res:
                text = res.read().decode()
                return res.status, json.loads(text) if text else None
        except urllib.error.HTTPError as err:
            return err.code, err.read().decode()

    def get(self, path):
        with urllib.request.urlopen(self.base + path, timeout=10) as res:
            return json.loads(res.read())

    def sessions(self):
        return self.get('/api/sessions')['sessions']

    def session(self, sid):
        return next((s for s in self.sessions() if s['id'] == sid), None)

    def until(self, sid, what, ok, seconds=30):
        found = {}

        def probe():
            found['s'] = self.session(sid)
            return found['s'] is not None and ok(found['s'])
        try:
            wait_for(probe, seconds, what)
        except AssertionError:
            raise AssertionError(f'{what}: {json.dumps(found.get("s"), ensure_ascii=False)[:2000]}')
        return found['s']

    def close(self):
        self.proc.terminate()
        try:
            self.proc.wait(10)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        self.log.close()


class Watcher:
    """Reads Slorp's sessions every 100 ms and keeps each change of how one stands."""

    def __init__(self, slorp):
        self.slorp, self.rows, self.last, self.stopped = slorp, [], {}, False
        self.lock = threading.Lock()
        threading.Thread(target=self.run, daemon=True).start()

    def run(self):
        while not self.stopped:
            try:
                for s in self.slorp.sessions():
                    row = {'id': s['id'], 'status': s['status'], 'lastPrompt': s.get('lastPrompt', ''),
                           'lastReply': s.get('lastReply', ''), 'replies': [(r['id'], r['state']) for r in s.get('replies', [])],
                           'ends': [(e['turn'], e['outcome']) for e in s.get('ends', [])]}
                    if self.last.get(s['id']) != row:
                        self.last[s['id']] = row
                        with self.lock:
                            self.rows.append(dict(row, at=time.time() * 1000))
            except OSError:
                pass
            time.sleep(0.1)

    def of(self, sid, since=0):
        with self.lock:
            return [r for r in self.rows if r['id'] == sid and r['at'] >= since]


class Gate:
    def __init__(self, root, model, env, real, wrapper, rec, slorp, watcher, work):
        self.root, self.model, self.env, self.real, self.wrapper, self.rec = root, model, env, real, wrapper, rec
        self.slorp, self.watcher, self.work = slorp, watcher, work
        self.note = work/'note.txt'
        # The turn of each session that Slorp's Stop cut short, which no turn.complete ends.
        self.cut = set()

    def roster(self):
        out = subprocess.run([self.real, 'agents', '--json', '--all'], env=self.env, capture_output=True, text=True, timeout=30)
        return json.loads(out.stdout or '[]')

    def row(self, sid):
        return next((r for r in self.roster() if r.get('sessionId') == sid), None)

    def transcript(self, sid):
        path, = (Path(self.env['HOME'])/'.claude/projects').glob(f'*/{sid}.jsonl')
        return [json.loads(line) for line in path.read_text().splitlines() if line.strip()]

    def start(self, prompt):
        """Start a session from Slorp, as the page does; its id, and the recorder's mark before it."""
        mark = self.rec.mark()
        known = {s['id'] for s in self.slorp.sessions()}
        status, out = self.slorp.post('/api/sessions', {'agent': 'claude', 'dir': str(self.work), 'model': 'haiku',
                                                        'prompt': prompt, 'requestId': str(uuid.uuid4())})
        assert status == 202, (status, out)
        sid = out.get('sessionId') or wait_for(lambda: [s['id'] for s in self.slorp.sessions() if s['id'] not in known],
                                               30, 'the new session to be listed')[0]
        return sid, mark

    def queue(self, sid, text):
        status, reply = self.slorp.post(f'/api/sessions/{sid}/reply', {'text': text})
        assert status == 202, (status, reply)
        return reply

    def state(self, sid, reply):
        return self.queued(sid, reply).get('state')

    def queued(self, sid, reply):
        """The reply as Slorp shows it now, or {} when it does not."""
        return next((r for r in (self.slorp.session(sid) or {}).get('replies', []) if r['id'] == reply['id']), {})

    def ended(self, sid, turn, seconds=15):
        """How Slorp's snapshot says a turn of the session ended, once it has filed it."""
        s = self.slorp.until(sid, f'the end of turn {turn} to be filed',
                             lambda s: any(e['turn'] == turn for e in s.get('ends', [])), seconds)
        return next(e for e in s['ends'] if e['turn'] == turn)

    def turn(self, sid, mark, seconds=30):
        """The first turn of a session begun since mark, and its end."""
        start = self.rec.wait('turn.start', mark, seconds, sessionId=sid)
        done = self.rec.wait('turn.complete', mark, seconds, sessionId=sid, turnId=start['turnId'])
        return start, done

    def reply(self, sid, text, seconds=30):
        """Queue a reply and see it delivered and begin a turn of its own, whose end Slorp files naming the
        reply alone, as its reason says: the turn's start and end."""
        mark = self.rec.mark()
        reply = self.queue(sid, text)
        start, done = self.turn(sid, mark, seconds)
        submit = self.rec.all('prompt.submit', mark, sessionId=sid)[0]
        assert submit['origin'] == {'kind': 'plugin', 'name': 'slorp', 'asUser': True} and submit['turnId'] is None, submit
        assert start['text'] == text, parted(start['text'], text)
        wait_for(lambda: self.state(sid, reply) == 'delivered', 10, 'the reply to be acknowledged delivered')
        end = self.ended(sid, done['turnId'])
        assert end.get('replies') == [reply['id']] and end['outcome'] == OUTCOMES[done['reason']] and not end.get('joined'), (reply, end)
        return start, done

    def outcome(self, sid, text, reason, answer):
        start, done = self.reply(sid, text)
        got = {k: done[k] for k in ('reason', 'isAborted', 'answer')}
        assert got == {'reason': reason, 'isAborted': False, 'answer': answer}, (text, done)
        return done

    def quiet(self, sid, mark, seconds):
        """See a session raise no prompt.submit and no turn for a while."""
        deadline = time.time() + seconds
        while time.time() < deadline:
            heard = [e for e in self.rec.all(since=mark, sessionId=sid) if e['ev'] in ('prompt.submit', 'turn.start', 'turn.complete')]
            assert not heard, heard
            time.sleep(0.2)

    def settles(self, sid, what, ok, seconds=12):
        """A value Slorp shows once its roster has been read again."""
        return self.slorp.until(sid, what, ok, seconds)


def one_session(g):
    """U1, U2, U3, U5 and U7 on one session Slorp starts and replies to."""
    first = '\n  say first ;; ' + BODY + '\n\n  '
    sid, mark = g.start(first)
    began = mark
    start, done = g.turn(sid, mark, 60)
    submit = g.rec.all('prompt.submit', mark, sessionId=sid)[0]
    assert submit['origin'] == {'kind': 'composer'} and submit['turnId'] is None, submit
    assert start['text'] == first.strip() and start['text'] != first, parted(start['text'], first.strip())
    assert {k: done[k] for k in ('reason', 'isAborted', 'answer')} == {'reason': 'answer', 'isAborted': False, 'answer': 'first'}, done
    passed(f'U3: a session Slorp starts raises `turn.start` for its first prompt, from the command line, and '
           f'`turn.complete` with the same turnId, reason `answer` and answer {done["answer"]!r}; `prompt.submit` '
           f'says origin `composer`')
    passed(f'U2: the first prompt\'s `turn.start` text is the message Slorp was given less the space round it, '
           f'which POST /api/sessions trims: the {len(start["text"])} runes left, blank lines, tabs and all, byte for byte')
    end = g.ended(sid, start['turnId'])
    assert end['outcome'] == 'answered' and not end.get('replies') and not end.get('joined'), end
    passed('Ends: Slorp files the end of a session\'s first turn by its turnId, `answered`, naming no reply, '
           'whether or not its roster had listed the session when the turn ended')

    row = g.row(sid)
    assert row and (row.get('status'), row.get('state'), row.get('kind')) == ('idle', 'working', 'background'), row
    passed('U1: once a background session\'s turn has ended its roster row reads status `idle`, state `working`; '
           'neither says `done`')
    try:
        g.settles(sid, 'Slorp to read the roster', lambda s: s['status'] == 'working', seconds=8)
        seen('U1: Slorp reads that row as `working`: the session\'s status goes from `idle`, which `turn.complete` '
             'set, back to `working` at its next roster read, with no turn running')
    except AssertionError as err:
        seen(f'U1: Slorp did not show the ended session as working within 8 s: {err}')
    s = g.settles(sid, 'LastPrompt to settle', lambda s: s['lastPrompt'] == head(first))
    whole = [r for r in g.watcher.of(sid) if r['lastPrompt'] == start['text']]
    passed(f'U2: LastPrompt settles to the transcript\'s reading, the trimmed head of 8,000 runes and `…` '
           f'({len(s["lastPrompt"])} runes)')
    if whole:
        seen('U2: before that, LastPrompt was the whole of `turn.start`\'s text, as the bridge event route sets it, '
             f'uncut at {len(start["text"])} runes')

    # Replies, each a turn of its own, the text of each byte for byte.
    spaced = '\n\n  say one ;; ' + BODY + '\n\n  '
    shapes = [(spaced, 'one'), ('say crlf ;; line one\r\nline two\r\n\r\nline four', 'crlf'),
              ('# heading ;; say hash', 'hash'), ('!echo hi ;; say bang', 'bang')]
    turns = [start['turnId']]
    for text, answer in shapes:
        start, done = g.reply(sid, text)
        assert done['reason'] == 'answer' and done['answer'] == answer, done
        turns.append(start['turnId'])
        if text is spaced:
            s = g.settles(sid, 'LastPrompt of the spaced reply to settle', lambda s: s['lastPrompt'] == head(spaced))
            assert not s['lastPrompt'].startswith('\n'), s['lastPrompt'][:20]
    row = g.row(sid)
    assert (row.get('status'), row.get('state')) == ('idle', 'working'), row
    passed(f'U1: {len(shapes)} replies queued through Slorp while the session was idle were each delivered and '
           f'began a turn of its own, {len(set(turns))} turnIds in all')
    passed('U2: each reply\'s `turn.start` text is the reply byte for byte, over all of its runes: space and blank '
           'lines at both ends, CRLFs, tabs, accents, kana and an emoji, a leading `#` and a leading `!`; '
           f'LastPrompt settles to its trimmed head, beginning {head(spaced)[:8]!r} where the reply began {spaced[:8]!r}')

    done = g.outcome(sid, f'note looking ;; read {g.note} ;; say six', 'answer', 'six')
    passed('U3: a turn that reads a file and then answers ends `answer`, its answer the final message alone')
    passed(f'Ends: each of the {len(shapes) + 1} turns a reply began has its end filed by Slorp naming that reply '
           'alone, `answered`, not joined')
    g.outcome(sid, 'empty', 'answer', '')
    passed('U3/U5: a turn whose response has no content ends `answer` with answer ""')
    mark = g.rec.mark()
    g.outcome(sid, f'note before ;; read {g.note} ;; empty', 'answer', '')
    passed('U5: a turn that says something, calls a tool and then answers with nothing ends `answer` with answer "", '
           'not what it said before the tool call; Slorp files it `answered` naming its reply, the answer\'s text '
           'being what its Go tests cover, since the snapshot carries none')
    try:
        s = g.settles(sid, 'LastReply to change', lambda s: s['lastReply'] == 'before', seconds=8)
        seen('U5: Slorp\'s LastReply then reads `before`, the transcript\'s last text, though `turn.complete` said ""')
    except AssertionError:
        seen(f'U5: Slorp\'s LastReply after it: {g.slorp.session(sid)["lastReply"]!r}')
    g.outcome(sid, 'fail 400', 'error', '')
    g.outcome(sid, f'note before ;; read {g.note} ;; fail 400', 'error', '')
    g.outcome(sid, 'fail 529', 'error', '')
    passed('U3: a turn whose model answers 400, one that calls a tool first, and one answered 529 to the last retry '
           'each end `error`, isAborted false, answer ""; Slorp files each `failed`, naming its reply')
    try:
        s = g.settles(sid, 'LastReply to read the error', lambda s: s['lastReply'].startswith('API Error'), seconds=8)
        seen(f'U3: Slorp\'s LastReply then reads {s["lastReply"]!r}, from the transcript')
    except AssertionError:
        seen(f'U3: Slorp\'s LastReply after the errors: {g.slorp.session(sid)["lastReply"]!r}')
    retried = g.outcome(sid, 'refuse no ;; say yes', 'answer', 'yes')
    refused = g.reply(sid, 'refuse no ;; refuse again')[1]
    assert (refused['reason'], refused['isAborted'], refused['answer']) == ('refusal', False, 'again'), refused
    assert refused['refusal'] == {'category': None, 'explanation': None}, refused
    passed('U3: a response stopped as a refusal is asked again; answered then, the turn ends `answer` with the '
           'second answer, and refused again it ends `refusal`, answer the refused text, refusal '
           f'{json.dumps(refused["refusal"])}; Slorp files it `refused`, naming its reply')
    row = g.row(sid)
    assert (row.get('status'), row.get('state')) == ('idle', 'blocked'), row
    passed('U3: after a turn that ends `refusal` the roster row reads status `idle`, state `blocked`')
    try:
        g.settles(sid, 'Slorp to read the refused session', lambda s: s['status'] == 'waiting', seconds=8)
        seen('U3: Slorp reads that row as `waiting`, as it reads a session at a permission prompt')
    except AssertionError as err:
        seen(f'U3: Slorp did not show the refused session as waiting within 8 s: {err}')

    # A reply queued while a turn runs waits for it to end.
    mark = g.rec.mark()
    held = g.queue(sid, f'hold join ;; read {g.note} ;; say eleven')
    wait_for(lambda: g.model.held('join'), 30, 'the turn to be held')
    running = g.rec.wait('turn.start', mark, sessionId=sid)
    later = g.queue(sid, 'say twelve')
    wait_for(lambda: g.state(sid, later) == 'claimed', 10, 'the second reply to be claimed')
    time.sleep(3)
    assert not g.rec.all('prompt.submit', mark, sessionId=sid, text='say twelve'), 'the reply entered the running turn'
    g.model.release('join')
    first_done = g.rec.wait('turn.complete', mark, sessionId=sid, turnId=running['turnId'])
    second = g.rec.wait('turn.start', mark, sessionId=sid, text='say twelve')
    second_done = g.rec.wait('turn.complete', mark, sessionId=sid, turnId=second['turnId'])
    assert first_done['answer'] == 'eleven' and second_done['answer'] == 'twelve', (first_done, second_done)
    assert second['at'] >= first_done['at'] and second['turnId'] != running['turnId'], (first_done, second)
    wait_for(lambda: g.state(sid, held) == g.state(sid, later) == 'delivered', 10, 'both delivered')
    ends = g.ended(sid, running['turnId']), g.ended(sid, second['turnId'])
    assert [e.get('replies') for e in ends] == [[held['id']], [later['id']]] and not any(e.get('joined') for e in ends), ends
    passed('U3: a reply claimed while a turn runs is not submitted into it; it waits for the turn\'s '
           '`turn.complete` and then begins a turn of its own, with its own `turn.start` and turnId; Slorp files '
           'each turn\'s end naming its own reply, neither joined')

    # A reply beginning with a slash.
    reasons = []
    for text in ('/x ;; say two', f'{g.note} says nine ;; say three', '  /x ;; say spaced'):
        mark = g.rec.mark()
        reply = g.queue(sid, text)
        wait_for(lambda: g.state(sid, reply) == 'dropped', 10, 'the reply to be acknowledged dropped')
        g.quiet(sid, mark, 4)
        reasons.append(g.queued(sid, reply).get('reason', ''))
        assert g.state(sid, reply) == 'dropped' and reasons[-1], g.queued(sid, reply)
    g.reply(sid, 'say still')
    passed('U2: a reply beginning with `/`, whether a command name, an absolute path or a command name after space, '
           'is never delivered: no `prompt.submit`, no turn, and the reply is acknowledged `dropped` with what '
           f'Claude Code said, {reasons[0]!r}; the next reply still goes through')

    # A compaction, which a response reporting a nearly full context brings on at the next turn.
    g.reply(sid, 'weigh 995000 ;; say heavy')
    mark = g.rec.mark()
    start, done = g.reply(sid, 'say next', seconds=60)
    compact = g.rec.wait('session.compact', mark, sessionId=sid)
    assert compact['trigger'] == 'auto' and start['at'] <= compact['at'] <= done['at'], (start, compact, done)
    assert done['answer'] == 'next' and done['reason'] == 'answer', done
    g.reply(sid, 'say after')
    mine = g.rec.all(since=began)
    assert {e['sessionId'] for e in mine} == {sid}, {e['sessionId'] for e in mine}
    rows = g.transcript(sid)
    assert any(r.get('subtype') == 'compact_boundary' for r in rows), 'no compact_boundary in the transcript'
    assert {r['sessionId'] for r in rows if r.get('sessionId')} == {sid}, {r['sessionId'] for r in rows if r.get('sessionId')}
    assert g.slorp.session(sid) and g.row(sid), 'the session left Slorp or the roster'
    n = len([e for e in mine if e['ev'] == 'turn.start'])
    passed(f'U7: the session kept its id through {n} turns and an automatic compaction mid-turn, whose turn kept '
           f'one turnId from `turn.start` to `turn.complete`: every probe event, every transcript entry, the roster '
           f'and Slorp name the one id')


def first_prompts(g):
    """U2 for the first prompt: what Claude Code makes of one that begins as a command might."""
    sid, mark = g.start('/x ;; say two')
    g.rec.wait('session.start', mark, sessionId=sid)
    g.quiet(sid, mark, 8)
    notes = [r.get('content') for r in g.transcript(sid) if r.get('type') == 'system']
    said = next((n for n in notes if str(n).startswith('Unknown command: /x')), None)
    assert said, notes
    assert g.slorp.session(sid)['lastPrompt'] == '', g.slorp.session(sid)
    passed(f'U2: a first prompt `/x ;; say two` runs as a command: no `prompt.submit`, no turn, and the transcript '
           f'says {said!r}')
    for text, answer in ((f'{g.note} says nine ;; say three', 'three'), ('# heading ;; say hash', 'hash'),
                         ('!echo hi ;; say bang', 'bang')):
        sid, mark = g.start(text)
        start, done = g.turn(sid, mark)
        assert start['text'] == text and done['answer'] == answer and done['reason'] == 'answer', (start, done)
    passed('U2: a first prompt beginning with an absolute path, `#` or `!` begins a turn with its text byte for byte')
    spaced = '  \n  say spaced  \n'
    mark = g.rec.mark()
    ran = subprocess.run([str(g.wrapper), '--bg', '--model', 'haiku', '--plugin-dir', str(PLUGIN), '--', spaced],
                         cwd=g.work, env=g.env, capture_output=True, text=True, timeout=60)
    assert 'backgrounded · ' in ran.stdout, ran.stdout + ran.stderr
    start = g.rec.wait('turn.start', mark)
    assert start['text'] == spaced, parted(start['text'], spaced)
    passed('U2: Claude Code itself keeps the space round a first prompt: started by `claude --bg` as Slorp starts one '
           'but without Slorp\'s trim, `turn.start` carries it byte for byte')


def stopped(g):
    """U3: what Slorp's Stop does to a turn in the middle of its answer."""
    sid, mark = g.start('stream 8 stopme')
    wait_for(lambda: g.model.held('stopme'), 60, 'the answer to stop half-way')
    start = g.rec.wait('turn.start', mark, sessionId=sid)
    g.settles(sid, 'the job to be known', lambda s: s.get('job'))
    status, out = g.slorp.post(f'/api/sessions/{sid}/stop', {})
    assert status == 204, (status, out)
    end = g.rec.wait('session.end', mark, 15, sessionId=sid)
    g.model.release('stopme')
    time.sleep(3)
    g.cut.add(start['turnId'])
    assert end['reason'] == 'other', end
    assert not g.rec.all('turn.complete', mark, sessionId=sid) and not g.rec.all('session.stop', mark, sessionId=sid)
    rows = g.transcript(sid)
    assert not [r for r in rows if r.get('type') == 'assistant' or r.get('subtype') == 'turn_duration'], rows[-3:]
    wait_for(lambda: g.slorp.session(sid) is None, 15, 'the stopped session to leave Slorp\'s sessions')
    assert any(a.get('id') == sid for a in g.slorp.get('/api/sessions').get('archive', [])), 'not in the archive'
    assert (g.row(sid) or {}).get('state') == 'stopped', g.row(sid)
    passed('U3: Slorp\'s Stop in the middle of an answer ends the session, not the turn: `session.end` reason '
           '`other`, no `session.stop` and no `turn.complete`; the transcript ends at the prompt, with no answer and no '
           'turn_duration; the session leaves Slorp\'s sessions for its archive, the roster row state `stopped`')


def attached(g):
    """U3: a prompt typed into a running turn, and an interrupt, from a terminal attached to the session."""
    sid, mark = g.start(f'hold typed ;; read {g.note} ;; say attached')
    wait_for(lambda: g.model.held('typed'), 60, 'the turn to be held')
    running = g.rec.wait('turn.start', mark, sessionId=sid)
    job = g.settles(sid, 'the job to be known', lambda s: s.get('job'))['job']
    term = Terminal(['claude', 'attach', job], g.work, g.env)
    term.wait('hold typed', 30)
    term.enter('say typed')
    typed = g.rec.wait('prompt.submit', mark, sessionId=sid, text='say typed')
    g.model.release('typed')
    done = g.rec.wait('turn.complete', mark, sessionId=sid, turnId=running['turnId'])
    time.sleep(3)
    assert typed['turnId'] == running['turnId'] and typed['origin'] == {'kind': 'composer'}, typed
    assert [e['turnId'] for e in g.rec.all('turn.start', mark, sessionId=sid)] == [running['turnId']]
    assert [e['turnId'] for e in g.rec.all('turn.complete', mark, sessionId=sid)] == [running['turnId']]
    end = g.ended(sid, running['turnId'])
    assert end.get('joined') and end['outcome'] == 'answered' and not end.get('replies'), end
    passed(f'U3: a prompt typed from an attached terminal while a turn runs joins it: `prompt.submit` carries the '
           f'running turnId, no `turn.start` of its own follows, and the one `turn.complete` (answer '
           f'{done["answer"]!r}) ends a turn whose `turn.start` text was the first prompt alone; Slorp files it '
           f'`answered` and joined')

    mark = g.rec.mark()
    term.enter('stream 8 esc')
    wait_for(lambda: g.model.held('esc'), 60, 'the answer to stop half-way')
    start = g.rec.wait('turn.start', mark, sessionId=sid)
    term.type('\x1b')
    done = g.rec.wait('turn.complete', mark, 15, sessionId=sid, turnId=start['turnId'])
    g.model.release('esc')
    stop = g.rec.all('session.stop', mark, sessionId=sid)
    assert [e['isTurnRunning'] for e in stop] == [True], stop
    assert (done['reason'], done['isAborted'], done['answer']) == ('aborted', True, HALF), done
    end = g.ended(sid, start['turnId'])
    assert end['outcome'] == 'interrupted' and not end.get('joined') and not end.get('replies'), end
    passed(f'U3: Esc from an attached terminal in the middle of an answer ends the turn `aborted`, isAborted true, '
           f'answer what was written so far ({done["answer"]!r}), after `session.stop` isTurnRunning true; Slorp '
           f'files it `interrupted`')


def large(g):
    """U6: a first prompt as long as Slorp takes."""
    big = ('say big ;; ' + BODY * 20).encode()[:START_LIMIT - 10].decode(errors='ignore').rstrip()
    big += 'x' * (START_LIMIT - len(big.encode()))
    assert len(big.encode()) == START_LIMIT and big == big.strip()
    status, out = g.slorp.post('/api/sessions', {'agent': 'claude', 'dir': str(g.work), 'prompt': big + 'x',
                                                 'requestId': str(uuid.uuid4())})
    assert status == 400 and 'too long' in out, (status, out)
    sid, mark = g.start(big)
    start, done = g.turn(sid, mark, 60)
    assert start['text'] == big, parted(start['text'], big)
    assert done['answer'] == 'big', done
    sent = [p['text'] for q in g.model.captured() for m in (q.get('body') or {}).get('messages', [])
            if m.get('role') == 'user' and isinstance(m.get('content'), list) for p in m['content'] if p.get('type') == 'text']
    assert big in sent, 'the model was not sent the prompt whole'
    passed(f'U6: a first prompt of {START_LIMIT:,} bytes ({len(big):,} runes) starts its session on '
           f'{platform.system()} {platform.release()} (ARG_MAX {os.sysconf("SC_ARG_MAX"):,}): `turn.start` carries it '
           f'whole and the model is sent it whole; a byte more is refused by Slorp')


def background(g, prompt, *args, bin=None):
    """Start a background session as Slorp's adapter does, with args ahead of the prompt: its job, its id and
    the recorder's mark before it. The wrapper adds the probe; with bin the real Claude Code, it does not."""
    mark = g.rec.mark()
    ran = subprocess.run([str(bin or g.wrapper), '--bg', *args, '--', prompt], cwd=g.work, env=g.env,
                         capture_output=True, text=True, timeout=60)
    assert 'backgrounded · ' in ran.stdout, ran.stdout + ran.stderr
    job = ran.stdout.split('backgrounded · ', 1)[1].split()[0]
    sid = g.rec.wait('classic.UserPromptSubmit', mark, 60)['sessionId']
    return job, sid, mark


def halted(g, job, sid, mark):
    """Stop a session as Slorp's Stop does and wait for it to end; a turn it cut short is noted."""
    claude(g.env, 'stop', job)
    g.rec.wait('session.end', mark, 30, sessionId=sid)
    ended = {e['turnId'] for e in g.rec.all('turn.complete', mark, sessionId=sid)}
    g.cut |= {e['turnId'] for e in g.rec.all('turn.start', mark, sessionId=sid)} - ended


def edits(g, sid, mark, target, text, mode, seconds=60):
    """See a session's Write of target answered with nothing asked, under mode."""
    start, done = g.turn(sid, mark, seconds)
    assert (done['reason'], done['answer']) == ('answer', 'wrote'), done
    assert target.read_text() == text, target
    used = g.rec.all('classic.PostToolUse', mark, sessionId=sid)
    assert [(e['tool'], e['mode']) for e in used] == [('Write', mode)], used
    assert not g.rec.all('classic.PermissionRequest', mark, sessionId=sid), 'a permission was asked for'
    prompt = g.rec.all('classic.UserPromptSubmit', mark, sessionId=sid)
    assert [e['mode'] for e in prompt] == [mode], prompt
    return start, done


def asks(g, sid, mark, target, mode):
    """See a session's Write of target stop at a permission prompt, under mode unless that is None."""
    asked = g.rec.wait('classic.PermissionRequest', mark, 60, sessionId=sid)
    assert asked['tool'] == 'Write' and mode in (None, asked['mode']), asked
    time.sleep(3)
    assert not target.exists() and not g.rec.all('turn.complete', mark, sessionId=sid), 'the edit went ahead'
    assert not g.rec.all('classic.PostToolUse', mark, sessionId=sid)
    return asked


def permissions(g):
    """G1 and G3 of the plan's permissions on the profile: what `--permission-mode` does to a background
    session's edit in its directory, against what the home's own settings do, and what a reopened session keeps
    of it."""
    bare = g.work/'bare.txt'
    job, sid, mark = background(g, f'write {bare} bare ;; say wrote', '--model', 'haiku')
    start, done = g.turn(sid, mark, 60)
    modes = [e['mode'] for e in g.rec.all('classic.UserPromptSubmit', mark, sessionId=sid)]
    asked = g.rec.all('classic.PermissionRequest', mark, sessionId=sid)
    seen(f'G1: a background session started with no flag, in a home whose settings name no mode, is in '
         f'`permission_mode` {modes}; its Write {"asked" if asked else "asked nothing"} and the file was '
         f'{"written" if bare.exists() else "not written"}')
    halted(g, job, sid, mark)

    settings = Path(g.env['HOME'])/'.claude/settings.json'
    kept = json.loads(settings.read_text())
    settings.write_text(json.dumps(dict(kept, permissions={'defaultMode': 'default'})))
    try:
        asked_at = g.work/'asked.txt'
        job, sid, mark = background(g, f'write {asked_at} asked ;; say wrote', '--model', 'haiku')
        asks(g, sid, mark, asked_at, 'default')
        row = g.row(sid) or {}
        halted(g, job, sid, mark)
        passed('G1: with `permissions.defaultMode` `default` in the user\'s settings, a background session started '
               'with no flag stops at a permission prompt for the Write, whose PermissionRequest names '
               '`permission_mode` `default`, and the file is not written')
        seen(f'G1: the roster row of the session at that prompt read status {row.get("status")!r}, '
             f'state {row.get("state")!r}')

        manual = g.work/'manual.txt'
        job, sid, mark = background(g, f'write {manual} manual ;; say wrote', '--model', 'haiku',
                                    '--permission-mode', 'manual')
        said = asks(g, sid, mark, manual, None)
        halted(g, job, sid, mark)
        seen(f'G1: `--permission-mode manual` asks for the Write too, its PermissionRequest naming '
             f'`permission_mode` {said["mode"]!r}')

        target = g.work/'accepted.txt'
        job, sid, mark = background(g, f'write {target} accepted ;; say wrote', '--model', 'haiku',
                                    '--permission-mode', 'acceptEdits')
        edits(g, sid, mark, target, 'accepted', 'acceptEdits')
        passed('G1: under the same settings, the same session started with `--permission-mode acceptEdits` writes the '
               'file with nothing asked: no PermissionRequest, and the Write\'s PostToolUse and the prompt\'s '
               'UserPromptSubmit each name `permission_mode` `acceptEdits`. The flag made the difference, and '
               'outranks the setting')

        refused = g.slorp.post('/api/sessions', {'agent': 'claude', 'dir': str(g.work), 'prompt': 'say no',
                                                 'permissionMode': 'bypassPermissions', 'requestId': str(uuid.uuid4())})
        assert refused == (400, 'permissionMode must be acceptEdits or auto\n'), refused
        through = g.work/'through.txt'
        mark = g.rec.mark()
        status, out = g.slorp.post('/api/sessions', {'agent': 'claude', 'dir': str(g.work), 'model': 'haiku',
                                                     'prompt': f'write {through} through ;; say wrote',
                                                     'permissionMode': 'acceptEdits', 'requestId': str(uuid.uuid4())})
        assert status == 202, (status, out)
        tsid = g.rec.wait('classic.UserPromptSubmit', mark, 60)['sessionId']
        edits(g, tsid, mark, through, 'through', 'acceptEdits')
        passed('G1: a session Slorp starts from POST /api/sessions with `permissionMode` `acceptEdits` writes the file '
               'with nothing asked, in `acceptEdits`; one naming `bypassPermissions` is refused with 400')

        # G3: reopened as Slorp's Resume does: while the roster still lists the session, `--bg --resume` alone.
        halted(g, job, sid, mark)
        again = g.work/'resumed.txt'
        mark = g.rec.mark()
        ran = subprocess.run([g.real, '--bg', '--resume', sid, '--', f'write {again} resumed ;; say wrote'],
                             cwd=g.work, env=g.env, capture_output=True, text=True, timeout=60)
        assert 'backgrounded · ' in ran.stdout, ran.stdout + ran.stderr
        job = ran.stdout.split('backgrounded · ', 1)[1].split()[0]
        edits(g, sid, mark, again, 'resumed', 'acceptEdits')
        passed('G3: a stopped session reopened with `--bg --resume <id>` while the roster lists it, as Slorp\'s Reopen '
               'does, keeps its id and its `acceptEdits`: it writes with nothing asked')

        # Once it has left the roster, Slorp's Resume passes the plugin, and Claude Code keeps no option it was
        # started with but what the transcript holds.
        halted(g, job, sid, mark)
        claude(g.env, 'rm', job)
        assert not g.row(sid), g.row(sid)
        removed = g.work/'removed.txt'
        job, rsid, mark = background(g, f'write {removed} removed ;; say wrote', '--resume', sid)
        assert rsid == sid, (rsid, sid)
        edits(g, sid, mark, removed, 'removed', 'acceptEdits')
        halted(g, job, sid, mark)
        modes = [r['permissionMode'] for r in g.transcript(sid) if r.get('type') == 'permission-mode']
        assert modes and set(modes) == {'acceptEdits'}, modes
        passed('G3: once it has been removed from the roster, a session reopened with `--bg --resume <id>` and no '
               '`--permission-mode` still keeps its id and its `acceptEdits`, over the settings\' `default`: the '
               'transcript records the mode, and a resume takes it from there')
    finally:
        settings.write_text(json.dumps(kept))

    job, sid, mark = background(g, 'say automatic', '--model', 'haiku', '--permission-mode', 'auto')
    g.turn(sid, mark, 60)
    modes = [e['mode'] for e in g.rec.all('classic.UserPromptSubmit', mark, sessionId=sid)]
    seen(f'G1: `--permission-mode auto` on the loopback model starts a session that answers, its UserPromptSubmit '
         f'naming `permission_mode` {modes}; whether Auto Mode decides anything is not shown here')


def invariants(g):
    """U3 over every turn the run heard."""
    starts, completes = g.rec.all('turn.start'), g.rec.all('turn.complete')
    assert all(e['agentId'] is None for e in starts + completes), 'a subagent\'s turn'
    ids = [e['turnId'] for e in starts]
    assert len(ids) == len(set(ids)), 'two turns shared a turnId'
    order = {id(e): n for n, e in enumerate(g.rec.all())}
    for done in completes:
        before = [s for s in starts if s['turnId'] == done['turnId'] and s['sessionId'] == done['sessionId']
                  and order[id(s)] < order[id(done)]]
        assert len(before) == 1, f'a turn.complete with no turn.start before it: {done}'
    ended = {e['turnId'] for e in completes}
    assert {i for i in ids if i not in ended} == g.cut, {i for i in ids if i not in ended}
    passed(f'U3: over all {len(starts)} turns heard, every turnId is its own, every `turn.complete` follows the '
           f'`turn.start` of its turnId in the same session, and only the turns a Stop cut short have no '
           f'`turn.complete`')


SCENARIOS = {'session': one_session, 'first': first_prompts, 'stop': stopped, 'attached': attached, 'large': large,
             'permissions': permissions}


def trace(rec, watcher):
    lines = []
    for e in rec.all():
        fields = {k: (v[:120] + '…' if isinstance(v, str) and len(v) > 120 else v) for k, v in e.items() if k not in ('ev', 'at')}
        fields['sessionId'] = fields.get('sessionId', '')[:8]
        lines.append((e['at'], 'probe  ' + e['ev'] + ' ' + json.dumps(fields, ensure_ascii=False)[:300]))
    for r in watcher.rows if watcher else []:
        fields = {k: (r[k][:60] + '…' if isinstance(r[k], str) and len(r[k]) > 60 else r[k]) for k in ('status', 'lastPrompt', 'lastReply', 'replies')}
        lines.append((r['at'], f'slorp  {r["id"][:8]} ' + json.dumps(fields, ensure_ascii=False)[:300]))
    if lines:
        first = min(at for at, _ in lines)
        for at, line in sorted(lines, key=lambda x: x[0]):
            print(f'  {at - first:9.0f} ms  {line}', flush=True)


def gate(show, only):
    with workspace() as root:
        model = Model()
        env = environment(root, model)
        version = claude(env, '--version').stdout.strip()
        assert version.startswith(VERSION + ' '), f'this gate is for Claude Code {VERSION}, not {version}'
        real = shutil.which('claude', path=env['PATH'])
        rec = Recorder()
        probe = root/'probe'
        (probe/'.claude-plugin').mkdir(parents=True)
        (probe/'hooks').mkdir()
        (probe/'.claude-plugin/plugin.json').write_text(json.dumps(
            {'name': 'slorp-turn-gate', 'version': '0.0.1', 'description': 'Records how turns begin and end.', 'author': {'name': 'gate'}}))
        (probe/'hooks/hooks.json').write_text(json.dumps({'modules': ['./register.ts']}))
        (probe/'hooks/register.ts').write_text(PROBE.replace('__BASE__', rec.url))
        wrapper = root/'claude'
        wrapper.write_text(f'#!/bin/sh\nif [ "$1" = --bg ]; then shift; exec "{real}" --bg --plugin-dir "{probe}" "$@"; fi\n'
                           f'exec "{real}" "$@"\n')
        wrapper.chmod(0o755)
        work = root/'work'
        work.mkdir()
        (work/'note.txt').write_text('The lighthouse keeper counted nine ships.\n')
        slorp = watcher = None
        try:
            slorp = Slorp(root, env, wrapper)
            configure(env, slorp.base, work)
            settings = Path(env['HOME'])/'.claude/settings.json'
            kept = json.loads(settings.read_text())
            kept['env']['CLAUDE_CODE_MAX_RETRIES'] = '1'
            settings.write_text(json.dumps(kept))
            assert claude(env, 'agents', '--json', '--all').stdout.strip() == '[]', 'the home is not this run\'s own'
            watcher = Watcher(slorp)
            g = Gate(root, model, env, real, wrapper, rec, slorp, watcher, work)
            for name, scenario in SCENARIOS.items():
                if not only or name in only:
                    scenario(g)
            invariants(g)
            print('ALL PASS', flush=True)
        finally:
            if watcher:
                watcher.stopped = True
            if show:
                trace(rec, watcher)
            if slorp:
                slorp.close()
            model.close()
            rec.close()
            (root/'events.jsonl').write_text(''.join(json.dumps(e, ensure_ascii=False) + '\n' for e in rec.all()))
            (root/'model.jsonl').write_text(''.join(json.dumps(q) + '\n' for q in model.captured()))
            for row in json.loads(claude(env, 'agents', '--json', '--all').stdout or '[]'):
                if row.get('id'):
                    claude(env, 'stop', row['id'])
                    claude(env, 'rm', row['id'])
            for terminal in Terminal.spawned:
                terminal.close()
            # The home's daemon exits once it has no session and no client.
            try:
                wait_for(lambda: claude(env, 'daemon', 'status').stdout.startswith('not running'), 60,
                         'Claude Code\'s daemon for this home to exit')
            except AssertionError:
                print('LEFT RUNNING:', claude(env, 'daemon', 'status').stdout, flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    parser.add_argument('--trace', action='store_true', help='print every probe event and Slorp\'s reading of each session in order')
    parser.add_argument('--only', nargs='+', choices=list(SCENARIOS), help='run these scenarios alone')
    args = parser.parse_args()
    gate(args.trace, args.only)


if __name__ == '__main__':
    main()
