"""Claude Code 2.1.332 stream gate: what showing a response as it is written relies on, asserted against real sessions.

THIS GATE MAKES REAL REQUESTS on the account Claude Code is signed in to: eight small ones to Haiku in six
turns, beside what Claude Code sends for itself, such as naming a session. Run it by hand. Nothing runs it
for you.

A probe plugin, loaded with --plugin-dir and installed nowhere, hooks `turn.step` and the events round it and
posts what it hears to a loopback listener. A session in a pseudoterminal and one started with --bg are then
driven, and what the probe heard is compared with the sessions' transcripts as internal/claude reads them:

- `turn.step` yields a response's text as it is generated, in the terminal and in the background;
- a text block's chunks, joined, are the text of one transcript entry, which Slorp reads as one thing said;
- a turn's id and its steps' and blocks' numbers, which a block can be keyed by;
- what an interrupt does to a step's stream and to `turn.complete`;
- what a prompt typed into a running turn does to `turn.start` and to what Slorp reads as said.

The sessions have the account's own settings and plugins, the Read tool alone, and a folder of the gate's own
under the temporary directory. Their transcripts are removed at the end, and the background session is
stopped and removed. What Claude Code keeps of that folder for itself stays: its entry in the state file and
an empty project folder. `--trace` prints every event and transcript entry in order; SLORP_SMOKE_KEEP=1
keeps the gate's files and the transcripts.
"""

import argparse
from datetime import datetime
import fcntl
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import pty
import re
import shutil
import struct
import subprocess
import sys
import tempfile
import termios
import threading
import time

VERSION = '2.1.332'
# A gate session has the Read tool alone and none of the account's MCP servers.
SESSION = ['--model', 'haiku', '--tools', 'Read', '--strict-mcp-config']
NOTE = 'The lighthouse keeper counted nine ships.'

REGISTER = r"""
const BASE = '__BASE__'
let sessionId = ''
let queue: object[] = []
let sending: Promise<unknown> = Promise.resolve()

function note($: any, ev: string, fields: object = {}) {
  queue.push({ ev, at: Date.now(), sessionId, ...fields })
  sending = sending.then(() => {
    if (!queue.length) return
    const body = JSON.stringify(queue)
    queue = []
    return $.http.fetch(BASE + '/events', { method: 'POST', headers: { 'content-type': 'application/json' }, body }).catch(() => {})
  })
  return sending
}

export const register = (on: any) => {
  on('session.start', async ($: any, e: any, next: any) => {
    sessionId = await $.session.id()
    note($, 'session.start', { cwd: e.cwd, isInteractive: e.isInteractive })
    return next(e)
  })
  on('prompt.submit', ($: any, e: any, next: any) => {
    note($, 'prompt.submit', { text: e.text, turnId: e.turnId ?? null })
    return next(e)
  })
  on('turn.start', ($: any, e: any, next: any) => {
    note($, 'turn.start', { turnId: e.turnId, agentId: e.agentId ?? null, text: e.text })
    return next(e)
  })
  on('turn.step', async function* ($: any, e: any, next: any) {
    const step = { turnId: e.turnId, step: e.index, agentId: e.agentId ?? null }
    note($, 'step.begin', step)
    let how = 'left'
    try {
      const stream = next(e)
      for await (const chunk of stream) {
        note($, 'chunk', { ...step, kind: chunk.kind, index: chunk.index ?? null, text: chunk.text ?? null })
        yield chunk
      }
      const result = await stream.result
      how = 'returned'
      note($, 'step.result', { ...step, answer: result.answer, stopReason: result.stopReason })
      return result
    } catch (err) {
      how = 'threw ' + String(err)
      throw err
    } finally {
      note($, 'step.end', { ...step, how })
    }
  })
  on('turn.complete', ($: any, e: any, next: any) => {
    note($, 'turn.complete', { turnId: e.turnId, agentId: e.agentId ?? null, reason: e.reason, isAborted: e.isAborted, answer: e.answer })
    return next(e)
  })
  on('session.stop', ($: any, e: any, next: any) => {
    note($, 'session.stop', { isTurnRunning: e.isTurnRunning })
    return next(e)
  })
  on('session.end', async ($: any, e: any, next: any) => {
    await note($, 'session.end', { reason: e.reason })
    return next(e)
  })
}
"""


def passed(text):
    print('PASS:', text, flush=True)


def seen(text):
    print('SEEN:', text, flush=True)


def wait_for(check, seconds, what):
    deadline = time.time() + seconds
    while time.time() < deadline:
        found = check()
        if found:
            return found
        time.sleep(0.05)
    raise AssertionError(f'timed out after {seconds}s waiting for {what}')


class Recorder:
    """The listener the probe posts to. An event's `at` is the probe's own clock, in milliseconds."""

    def __init__(self):
        self.events = []
        self.lock = threading.Lock()
        recorder = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                batch = json.loads(self.rfile.read(int(self.headers.get('content-length', 0))))
                arrived = time.time() * 1000
                with recorder.lock:
                    recorder.events += [dict(e, arrived=arrived) for e in batch]
                self.send_response(204)
                self.send_header('content-length', '0')
                self.end_headers()

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.url = f'http://127.0.0.1:{self.server.server_address[1]}'
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def mark(self):
        with self.lock:
            return len(self.events)

    def all(self, ev=None, span=(0, None), **fields):
        """The events of a span of marks, of one kind and with the given fields when those are named."""
        with self.lock:
            events = self.events[span[0]:span[1]]
        return [e for e in events if (ev is None or e['ev'] == ev) and all(e.get(k) == v for k, v in fields.items())]

    def wait(self, ev, since=0, seconds=60, **fields):
        return wait_for(lambda: self.all(ev, (since, None), **fields), seconds, f'{ev} {fields or ""}')[0]


class Terminal:
    """Claude Code's terminal UI in a pseudoterminal."""

    def __init__(self, argv, cwd, env):
        self.output = b''
        self.lock = threading.Lock()
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            try:
                fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack('HHHH', 50, 160, 0, 0))
                os.chdir(cwd)
                os.execvpe(argv[0], argv, env)
            finally:
                os._exit(127)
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

    def close(self):
        try:
            self.enter('/exit')
            wait_for(lambda: os.waitpid(self.pid, os.WNOHANG)[0], 10, 'the terminal to exit')
        except (AssertionError, OSError):
            try:
                os.kill(self.pid, 9)
                os.waitpid(self.pid, 0)
            except OSError:
                pass


def environment():
    """This process's environment without what a Claude Code session sets for its own children."""
    return {k: v for k, v in os.environ.items() if not k.startswith('CLAUDE') or k == 'CLAUDE_CONFIG_DIR'}


def claude(*args, cwd=None, seconds=30):
    return subprocess.run(['claude', *args], cwd=cwd, env=environment(), capture_output=True, text=True, timeout=seconds)


def transcript(session):
    home = Path(os.environ.get('CLAUDE_CONFIG_DIR') or Path.home() / '.claude')
    found = list((home / 'projects').glob(f'*/{session}.jsonl'))
    assert len(found) == 1, f'{len(found)} transcripts for {session}'
    return found[0]


def entries(path):
    return [json.loads(line) for line in path.read_text().splitlines() if line.strip()]


def stamp(entry):
    """When a transcript entry says it was written, in milliseconds, or None when it does not say."""
    at = entry.get('timestamp')
    return datetime.fromisoformat(at.replace('Z', '+00:00')).timestamp() * 1000 if at else None


def typed(content):
    """internal/claude's typed: what the user typed in a user entry, '' for anything else."""
    if isinstance(content, list):
        if any(b.get('type') == 'tool_result' for b in content):
            return ''
        content = '\n\n'.join(b.get('text', '') for b in content if b.get('type') == 'text')
    if not isinstance(content, str):
        return ''
    text = content.strip()
    return '' if text.startswith('<') or text.startswith('[Request interrupted') else text


def assistant_text(content):
    """internal/claude's assistantText: an assistant entry's text blocks, each trimmed."""
    blocks = [b.get('text', '').strip() for b in content if isinstance(b, dict) and b.get('type') == 'text']
    return '\n\n'.join(b for b in blocks if b)


def reading(rows):
    """What internal/claude's tail makes of a transcript: (what, entry, text, said after it) for each entry
    that is a prompt, which empties said, or something said, which adds to it."""
    said = []
    for e in rows:
        if e.get('isSidechain'):
            continue
        content = (e.get('message') or {}).get('content')
        if e.get('type') == 'user' and not e.get('isMeta') and not e.get('isCompactSummary'):
            if text := typed(content):
                said = []
                yield 'prompt', e, text, said
        elif e.get('type') == 'assistant' and isinstance(content, list):
            if text := assistant_text(content):
                said = said + [text]
                yield 'said', e, text, said


def blocks(events):
    """The main loop's text blocks among events, in order: (turn id, step, block index) -> text."""
    out = {}
    for e in events:
        if e['ev'] == 'chunk' and e['kind'] == 'text' and e['agentId'] is None:
            key = (e['turnId'], e['step'], e['index'])
            out[key] = out.get(key, '') + e['text']
    return out


def spread(recorder, span, where):
    """The text of a span's longest step arrived in pieces over time, not at the step's end."""
    steps = {}
    for e in recorder.all('chunk', span, kind='text'):
        steps.setdefault((e['turnId'], e['step']), []).append(e)
    (turn, step), chunks = max(steps.items(), key=lambda kv: len(kv[1]))
    end = recorder.all('step.end', span, turnId=turn, step=step)[0]
    gaps = sorted(b['at'] - a['at'] for a, b in zip(chunks, chunks[1:]))
    took = chunks[-1]['at'] - chunks[0]['at']
    late = sorted(e['arrived'] - e['at'] for e in chunks)
    assert len(chunks) >= 10 and took >= 300, (len(chunks), took)
    passed(f'{where}: `turn.step` yielded a block\'s text as {len(chunks)} chunks over {took} ms, a median '
           f'{gaps[len(gaps) // 2]} ms apart, the first {end["at"] - chunks[0]["at"]} ms before its step ended; '
           f'posted on, each reached the listener a median {late[len(late) // 2]:.0f} ms after it was yielded')


def said_as_heard(recorder, session, rows, where):
    """Every text block of a step that ran to its end is the one text block of one transcript entry, byte
    for byte, and Slorp reads them, trimmed, in the order they were heard."""
    whole = {(e['turnId'], e['step']) for e in recorder.all('step.result', sessionId=session) if e['stopReason']}
    heard = [text for key, text in blocks(recorder.all(sessionId=session)).items() if key[:2] in whole and text.strip()]
    written = []
    for e in rows:
        if e.get('type') == 'assistant' and not e.get('isSidechain'):
            texts = [b['text'] for b in e['message']['content'] if b.get('type') == 'text']
            assert len(texts) <= 1, f'{where}: an assistant entry of {len(texts)} text blocks'
            written += texts
    missing = [t for t in heard if t not in written]
    assert not missing, f'{where}: heard and not written as heard: {missing!r}'
    trimmed = [t.strip() for t in heard]
    read = [text for what, _, text, _ in reading(rows) if what == 'said' and text in trimmed]
    assert read == trimmed, f'{where}: Slorp reads {read!r} where {trimmed!r} was heard'
    ragged = sum(t != t.strip() for t in heard)
    passed(f'{where}: each of the {len(heard)} text blocks heard to its end is, byte for byte, the one text block '
           f'of one transcript entry, and Slorp reads them in that order as said ({ragged} had space at an end to trim)')


def two_blocks(recorder, span):
    start, done = recorder.all('turn.start', span)[0], recorder.all('turn.complete', span)[0]
    steps = recorder.all('step.begin', span)
    assert done['turnId'] == start['turnId'] and done['reason'] == 'answer', done
    assert [s['step'] for s in steps] == list(range(len(steps))) and len(steps) >= 2, steps
    assert all(s['turnId'] == start['turnId'] for s in steps), steps
    heard = blocks(recorder.all(span=span))
    assert len({step for _, step, _ in heard}) >= 2, f'text in one step only: {list(heard)}'
    assert all(turn == start['turnId'] for turn, _, _ in heard)
    passed(f'terminal: a turn of {len(steps)} steps has one turn id on its `turn.start`, each `turn.step` and its '
           f'`turn.complete`, steps numbered from 0, and text in blocks {[key[1:] for key in heard]} as (step, block)')


def interrupted(recorder, span, pressed, rows):
    """A turn interrupted while the text of its last step was arriving."""
    start, last = recorder.all('turn.start', span)[0], recorder.all('step.begin', span)[-1]
    step = {'turnId': last['turnId'], 'step': last['step']}
    ended, results = recorder.all('step.end', span, **step)[0], recorder.all('step.result', span, **step)
    stops, completes = recorder.all('session.stop', span), recorder.all('turn.complete', span)
    chunks = recorder.all('chunk', span, **step)
    heard = ''.join(e['text'] for e in chunks if e['kind'] == 'text')
    assert [e['isTurnRunning'] for e in stops] == [True], stops
    assert ended['how'] == 'returned' and len(results) == 1 and results[0]['stopReason'] is None, (ended, results)
    assert not any(e['kind'] == 'stop' for e in chunks) and all(e['at'] <= ended['at'] for e in chunks)
    assert len(completes) == 1 and completes[0]['turnId'] == start['turnId'], completes
    assert completes[0]['reason'] == 'aborted' and completes[0]['isAborted'] is True, completes
    passed(f'terminal: Esc while text was arriving: `session.stop` {stops[0]["at"] - pressed:.0f} ms after the key; '
           f'the step\'s stream ended with no `stop` chunk and a result without a stop reason, '
           f'{ended["at"] - stops[0]["at"]} ms after; `turn.complete` came {completes[0]["at"] - stops[0]["at"]} ms '
           f'after with the turn\'s id and reason `aborted`; no chunk followed')
    read = [text for what, _, text, _ in reading(rows) if what == 'said']
    seen(f'terminal: of the {len(heard)} characters heard of the interrupted block, `turn.complete` carried '
         f'{"the same" if completes[0]["answer"] == heard.strip() else "other"} text as its answer and the '
         f'transcript {"keeps the same text as an entry Slorp reads as said" if heard.strip() in read else "keeps no such entry"}')


def between(rows, first, last):
    """Slorp's reading of the entries written from one moment to another."""
    return [(what, text, said) for what, e, text, said in reading(rows) if first <= (stamp(e) or 0) <= last]


def joined(recorder, span, rows):
    """A prompt typed while a turn runs, ahead of a tool call the turn goes on to make."""
    starts, completes = recorder.all('turn.start', span), recorder.all('turn.complete', span)
    submits, steps = recorder.all('prompt.submit', span), recorder.all('step.begin', span)
    turn = starts[0]['turnId']
    assert len(submits) == 2 and submits[0]['turnId'] is None and submits[1]['turnId'] == turn, submits
    assert steps[0]['at'] < submits[1]['at'] < steps[-1]['at'], 'the second prompt was not typed before the last step'
    assert len(starts) == 1 and len(completes) == 1 and completes[0]['turnId'] == turn, (starts, completes)
    assert all(s['turnId'] == turn for s in steps)
    answer = recorder.all('step.result', span)[-1]['answer']
    assert 'pineapple' in answer.lower(), answer
    passed(f'terminal: a prompt typed {submits[1]["at"] - starts[0]["at"]} ms into a turn raised `prompt.submit` with '
           f'that turn\'s id and no `turn.start`; step {steps[-1]["step"]} of the same turn answered it, and the '
           f'turn had one `turn.complete`')
    read = between(rows, starts[0]['at'] - 1000, completes[0]['at'])
    assert [what for what, _, _ in read] == ['prompt'] + ['said'] * (len(read) - 1), read
    assert len(read[-1][2]) == len(read) - 1 and submits[1]['text'] not in [text for _, text, _ in read]
    kept = [e for e in rows if (e.get('attachment') or {}).get('type') == 'queued_command']
    assert any(e['attachment'].get('prompt') == submits[1]['text'] for e in kept), 'no queued_command entry'
    passed(f'terminal: the transcript keeps that prompt as a `queued_command` attachment, not a user entry: '
           f'Slorp reads no new prompt, and said goes on growing to {len(read[-1][2])} through the turn')


def queued(recorder, span, rows):
    """A prompt typed while a turn runs its last step."""
    starts, completes = recorder.all('turn.start', span), recorder.all('turn.complete', span)
    submits = recorder.all('prompt.submit', span)
    assert len(submits) == 2 and submits[1]['turnId'] == starts[0]['turnId'], submits
    assert submits[1]['at'] < completes[0]['at'], 'the second prompt was not typed while the turn ran'
    assert len(starts) == 2 and starts[1]['text'] == submits[1]['text'] and starts[1]['at'] > completes[0]['at'], starts
    assert [e['turnId'] for e in completes] == [e['turnId'] for e in starts], completes
    prompts = [e for what, e, text, _ in reading(rows) if what == 'prompt' and text == submits[1]['text']]
    assert len(prompts) == 1 and stamp(prompts[0]) > completes[0]['at'], prompts
    read = between(rows, stamp(prompts[0]), completes[1]['at'])
    assert [(what, len(said)) for what, _, said in read] == [('prompt', 0), ('said', 1)], read
    passed(f'terminal: a prompt typed into a turn\'s last step raised `prompt.submit` with that turn\'s id and '
           f'waited: {stamp(prompts[0]) - completes[0]["at"]:.0f} ms after the turn\'s `turn.complete` the transcript '
           f'took it as a user entry, which Slorp reads as a new prompt with nothing said, and '
           f'{starts[1]["at"] - stamp(prompts[0]):.0f} ms after that a `turn.start` with its text began a turn of its own')


def trace(recorder, session, rows):
    lines = []
    for e in recorder.all(sessionId=session):
        if e['ev'] == 'chunk' and e['kind'] != 'text':
            continue
        fields = {k: v for k, v in e.items() if k not in ('ev', 'at', 'arrived', 'sessionId', 'agentId')}
        lines.append((e['at'], 0, 'probe      ' + (e['ev'] + ' ' + json.dumps(fields))[:220]))
    read = {id(e): (what, said) for what, e, _, said in reading(rows)}
    for n, e in enumerate(rows):
        content = (e.get('message') or {}).get('content')
        what = f'{e.get("type")} {e.get("subtype") or ""} ' + json.dumps(content if content else e)[:150]
        if id(e) in read:
            what += f'   => Slorp: {read[id(e)][0]}, said holds {len(read[id(e)][1])}'
        lines.append((stamp(e) or (lines[-1][0] if lines else 0), n + 1, 'transcript ' + what))
    start = min(at for at, *_ in lines)
    for at, _, what in sorted(lines, key=lambda line: line[:2]):
        print(f'  {at - start:9.0f} ms  {what}', flush=True)


def terminal(recorder, plugin, work, show):
    term = Terminal(['claude', *SESSION, '--plugin-dir', str(plugin)], work, environment())
    spans, pressed = {}, []

    def turn(name, prompt, during=None, once='chunk'):
        """Type a prompt and wait for its turn to end, calling during at the turn's first text chunk or once
        its first step begins."""
        mark = recorder.mark()
        term.enter(prompt)
        if during:
            fields = {'kind': 'text'} if once == 'chunk' else {}
            recorder.wait(once, mark, seconds=60, **fields)
            during(mark)
        else:
            recorder.wait('turn.complete', mark, seconds=90)
        time.sleep(2)
        spans[name] = (mark, recorder.mark())

    def second(prompt, word):
        """Type another prompt into the running turn, and wait for the turn that says word to end."""
        def during(mark):
            term.enter(prompt)
            said = wait_for(lambda: [e for e in recorder.all('step.result', (mark, None)) if word in e['answer'].lower()],
                            120, f'an answer saying {word}')[0]
            recorder.wait('turn.complete', mark, seconds=60, turnId=said['turnId'])
        return during

    def escape(mark):
        wait_for(lambda: len(recorder.all('chunk', (mark, None), kind='text')) >= 8, 60, 'text to interrupt')
        pressed.append(time.time() * 1000)
        term.type('\x1b')
        recorder.wait('turn.complete', mark, seconds=20)
        time.sleep(3)

    try:
        try:
            session = recorder.wait('session.start', seconds=30)['sessionId']
        except AssertionError:
            # A folder Claude Code has not seen before is asked about first.
            assert 'trust' in term.text(), term.text()[-2000:]
            term.type('\r')
            session = recorder.wait('session.start', seconds=30)['sessionId']
        assert recorder.all('session.start')[0]['isInteractive'] is True
        time.sleep(2)
        turn('two blocks', 'Say in one short sentence that you will read the note. Then read note.txt with the Read '
             'tool. Then say in one short sentence what it says.')
        turn('interrupted', 'Count from 1 to 400, one number per line, and write nothing else.', escape)
        # Typed as the first step begins, the second prompt is waiting when the step's tool call returns.
        turn('joined', 'Read note.txt with the Read tool. Then say in one short sentence what it says.',
             second('Also say the word pineapple.', 'pineapple'), once='step.begin')
        turn('queued', 'Count from 1 to 300, one number per line, and write nothing else.',
             second('Say only the word mango.', 'mango'))
    finally:
        term.close()
    time.sleep(1)

    rows = entries(transcript(session))
    if show:
        trace(recorder, session, rows)
    two_blocks(recorder, spans['two blocks'])
    spread(recorder, spans['queued'], 'terminal')
    said_as_heard(recorder, session, rows, 'terminal')
    interrupted(recorder, spans['interrupted'], pressed[0], rows)
    joined(recorder, spans['joined'], rows)
    queued(recorder, spans['queued'], rows)


def background(recorder, plugin, work, show):
    mark = recorder.mark()
    ran = claude('--bg', *SESSION, '--plugin-dir', str(plugin), '--name', 'slorp-stream-gate', '--',
                 'Count from 1 to 200, one number per line, and write nothing else.', cwd=work)
    found = re.search(r'backgrounded · (\S+)', ran.stdout)
    assert found, ran.stdout + ran.stderr
    try:
        started = recorder.wait('session.start', mark, seconds=40)
        done = recorder.wait('turn.complete', mark, seconds=90)
        time.sleep(1)
    finally:
        claude('stop', found.group(1))
        claude('rm', found.group(1))
    session = started['sessionId']
    rows = entries(transcript(session))
    if show:
        trace(recorder, session, rows)
    assert done['reason'] == 'answer', done
    seen(f'background: `session.start` says isInteractive {started["isInteractive"]}')
    spread(recorder, (mark, None), 'background')
    said_as_heard(recorder, session, rows, 'background')


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    parser.add_argument('--only', choices=['terminal', 'background'])
    parser.add_argument('--trace', action='store_true', help='print every event and transcript entry in order')
    args = parser.parse_args()

    version = claude('--version').stdout.strip()
    assert version.startswith(VERSION + ' '), f'this gate is for Claude Code {VERSION}, not {version}'

    root = Path(tempfile.gettempdir()) / 'slorp-claude-stream-gate'
    shutil.rmtree(root, ignore_errors=True)
    plugin, work = root / 'plugin', root / 'work'
    (plugin / '.claude-plugin').mkdir(parents=True)
    (plugin / 'hooks').mkdir()
    work.mkdir()
    (work / 'note.txt').write_text(NOTE + '\n')
    recorder = Recorder()
    (plugin / '.claude-plugin' / 'plugin.json').write_text(json.dumps(
        {'name': 'slorp-stream-gate', 'version': '0.0.1', 'description': 'Records how a response arrives.', 'author': {'name': 'gate'}}))
    (plugin / 'hooks' / 'hooks.json').write_text(json.dumps({'modules': ['./register.ts']}))
    (plugin / 'hooks' / 'register.ts').write_text(REGISTER.replace('__BASE__', recorder.url))

    try:
        if args.only != 'background':
            terminal(recorder, plugin, work, args.trace)
        if args.only != 'terminal':
            background(recorder, plugin, work, args.trace)
        print('ALL PASS', flush=True)
    finally:
        sessions = sorted({e['sessionId'] for e in recorder.all() if e['sessionId']})
        if os.environ.get('SLORP_SMOKE_KEEP') == '1':
            (root / 'events.jsonl').write_text(''.join(json.dumps(e) + '\n' for e in recorder.all()))
            print('kept', root, 'and the transcripts of', sessions, flush=True)
        else:
            for session in sessions:
                try:
                    path = transcript(session)
                except AssertionError:
                    continue
                shutil.rmtree(path.with_suffix(''), ignore_errors=True)
                path.unlink()
            shutil.rmtree(root, ignore_errors=True)


if __name__ == '__main__':
    sys.exit(main())
