"""OpenCode 2.4.1 turn gate: what ties an ended turn, and its answer, to the message Slorp sent.

A Slorp built from this checkout, on a port of its own, starts sessions on the
installed OpenCode with its bundled plugin. A probe plugin in the isolated
global configuration rides into each managed runtime beside it and records
what its own event subscription hears, what the prompt hook is given, a
transcript read at each execution's end, and the requests the bundled plugin
makes of Slorp and of the transcript. Loopback models answer "Answer for TAG."
to a prompt naming tg:TAG, and hold, fail, say nothing or call a tool as the
tag asks. No account is used and no request leaves this machine; everything is
made under one temporary directory and removed.

What it asserts, so that an OpenCode that changes any of it fails here:

- A reply queued through Slorp after an execution has ended is claimed,
  submitted as a user message whose text is exactly the reply's, and begins an
  execution of its own, every time. A reply submitted while an execution runs,
  steered or queued, joins that execution, so one execution can hold several
  user messages.
- Text is stored, given to the prompt hook and sent to the model as written.
  Slorp trims a first prompt; the plugin's LastPrompt is trimmed and cut at
  8,000 UTF-16 units.
- An execution has no id. Its end is written to the transcript as an `idle`
  record whose id is the end event's with `msg_` for `evt_` and whose outcome
  is the event's. A read at the end holds the execution's finished messages
  before that record, and can hold the next execution's user message after it.
  Executions no user message began also end `succeeded`.
- A prompt can carry an id of the caller's choosing and metadata; both are
  stored on the user message, the id names it in every event, and the metadata
  never reaches the model.
- A model's 400, a content filter's stop and an interrupt are each heard
  once, as `.failed` or `.interrupted`; with --retries, a 500 is retried ten
  times and then heard once as `.failed`. Slorp's Stop is not heard at all.
- A first prompt of 200,000 bytes starts a session; Slorp refuses one more.
- A session keeps its id through many executions and two compactions.

Lines marked (plugin) assert what this checkout's plugin or Slorp does with
what OpenCode gives, the end Slorp files for each execution included, so that
a change to them is made on purpose. NOTE lines report timings that are not
asserted.
"""

import argparse
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import threading
import time
import urllib.parse
import uuid

from smoke import environment, model_config, native, port, request, stop, version, wait_for, workspace


PROBE = r"""
import { appendFileSync, readFileSync } from 'node:fs'
export default { id: 'slorp.turn-gate', setup(ctx, options = ctx.options) {
  const write = record => appendFileSync(options.out, JSON.stringify({ at: Date.now(), pid: process.pid, ...record }) + '\n')
  const stopped = new AbortController()
  const original = globalThis.fetch
  const auth = { authorization: 'Basic ' + Buffer.from('opencode:' + (process.env.OPENCODE_PASSWORD ?? '')).toString('base64'), 'x-turn-gate': '1' }
  const nativeURL = () => { try { return JSON.parse(readFileSync(process.env.SLORP_MANAGED_FILE, 'utf8')).opencodeURL } catch {} }
  let told = false
  async function read(sessionID, why, eventID) {
    const url = nativeURL()
    if (!url) return write({ type: 'read', sessionID, why, eventID, error: 'no native URL' })
    if (!told) { told = true; write({ type: 'native', url, password: process.env.OPENCODE_PASSWORD ?? '' }) }
    try {
      const messages = []
      let cursor
      do {
        const query = new URLSearchParams({ limit: '100', ...(cursor ? { cursor } : { order: 'asc' }) })
        const page = await (await original(`${url}/api/session/${sessionID}/message?${query}`, { headers: auth })).json()
        messages.push(...page.data)
        cursor = page.cursor?.next
      } while (cursor)
      write({ type: 'read', sessionID, why, eventID, messages })
    } catch (error) { write({ type: 'read', sessionID, why, eventID, error: String(error) }) }
  }
  let seq = 0
  globalThis.fetch = async (input, init) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const transcript = /\/api\/session\/[^/]+\/message/.test(url)
    if (init?.headers?.['x-turn-gate'] || !transcript && !(url.includes('/api/bridge/') && !url.includes('/api/bridge/say'))) return original(input, init)
    const n = ++seq
    let body
    try { body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined } catch {}
    write({ type: 'fetch', n, url, body })
    try {
      const response = await original(input, init)
      response.clone().text().then(text => {
        let parsed
        try { parsed = transcript && text ? JSON.parse(text) : undefined } catch {}
        write({ type: 'fetched', n, url, status: response.status, body: parsed })
      }, () => {})
      return response
    } catch (error) { write({ type: 'fetched', n, url, error: String(error) }); throw error }
  }
  const chased = new Set(), awaiting = new Map()
  async function chase(sessionID) {
    let order
    try { order = JSON.parse(readFileSync(options.chase, 'utf8')) } catch { return }
    if (order.sessionID !== sessionID || chased.has(order.text)) return
    chased.add(order.text)
    const sent = await ctx.session.prompt({ sessionID, text: order.text })
    awaiting.set(sent.id, sessionID)
    write({ type: 'chased', sessionID, sent })
  }
  void ctx.session.hook('prompt', input => {
    write({ type: 'prompt', sessionID: input.sessionID, messageID: input.messageID, text: input.prompt?.text, metadata: input.metadata, delivery: input.delivery })
  }).catch(error => write({ type: 'failed', error: 'hook: ' + error }))
  void (async () => {
    for await (const event of ctx.event.subscribe({ signal: stopped.signal })) {
      const { delta, ...data } = event.data ?? {}
      write({ type: 'event', event: delta === undefined ? event : { ...event, data } })
      const sid = data.sessionID
      if (!sid) continue
      if (/^session\.execution\.(succeeded|failed|interrupted)$/.test(event.type)) void read(sid, event.type, event.id)
      if (event.type === 'session.inbox.delivered' && awaiting.has(data.inboxID)) { awaiting.delete(data.inboxID); void read(sid, 'chase', event.id) }
      if (event.type === 'session.execution.succeeded') await chase(sid).catch(error => write({ type: 'failed', error: 'chase: ' + error }))
    }
  })().catch(error => write({ type: 'failed', error: String(error) }))
  return () => { stopped.abort(); globalThis.fetch = original }
} }
"""

TAG = re.compile(r'tg:([A-Za-z0-9_-]+)')
ENDS = ('session.execution.succeeded', 'session.execution.failed', 'session.execution.interrupted')
FIRST = '  \n/plan tg:a0 the first prompt\n\nwith a blank line  \n'
TEXTS = {
    'slash': '/review tg:u2-slash\n\nline two\n\n\n  indented line\t\nend  ',
    'at': '@build tg:u2-at please look at @README.md',
    'hash': '# Heading tg:u2-hash\n- item',
    'bang': '!ls -la tg:u2-bang',
    'blank': '  \n\t leading whitespace tg:u2-blank\n\ntrailing whitespace \n\n  ',
    'unicode': 'Ünïcödé — 日本語 עברית 𝄞 👩‍👩‍👧 é tg:u2-unicode\r\nCRLF line',
    # 12,011 runes, whose 8,000th UTF-16 unit is the first half of a 𝄞.
    'long': 'tg:u2-long\n' + '𝄞ab' * 4000,
}
BIG = 200_000


def answer(tag):
    return f'Answer for {tag}.'


def half(tag):
    return answer(tag)[:len(answer(tag)) // 2]


def shown_prompt(text):
    """What the plugin's snapshot gives as LastPrompt: the text trimmed and cut at 8,000 UTF-16 units."""
    return text.strip().encode('utf-16-le')[:16000].decode('utf-16-le', errors='replace')


def said(message):
    if message['type'] == 'assistant':
        return ''.join(c.get('text', '') for c in message['content'] if c['type'] == 'text')
    return message.get('text', '')


def seq(event):
    return (event.get('durable') or {}).get('seq', -1)


class Model(ThreadingHTTPServer):
    """Loopback chat completions that answer the tag in the last user message.

    A tag holding HOLD writes half its answer and waits to be released; FAIL is
    refused with a 400 and E500 with a 500; FILTER writes a line and stops for
    its content filter; EMPTY ends with no text; TOOL writes a line, calls a
    tool, and then ends with no text; FULL reports a nearly full context. A
    compaction request is answered with its own template.
    """
    daemon_threads = True

    def __init__(self):
        super().__init__(('127.0.0.1', 0), ModelHandler)
        self.lock = threading.Lock()
        self.records, self.gates = [], {}
        threading.Thread(target=self.serve_forever, daemon=True).start()

    def gate(self, tag):
        with self.lock:
            return self.gates.setdefault(tag, (threading.Event(), threading.Event()))

    def asked(self, tag):
        with self.lock:
            return [r for r in self.records if r['tag'] == tag]

    def close(self):
        with self.lock:
            for _, release in self.gates.values():
                release.set()
        self.shutdown()
        self.server_close()


class ModelHandler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get('Content-Length', '0'))))
        messages = body.get('messages', [])
        users = [m for m in messages if m['role'] == 'user']
        last = users[-1]['content'] if users else ''
        last = last if isinstance(last, str) else ''.join(c.get('text', '') for c in last)
        tag = next(iter(TAG.findall(last)), None)
        called = bool(messages) and messages[-1]['role'] == 'tool'
        with self.server.lock:
            self.server.records.append({'tag': tag, 'called': called, 'user': last, 'metadata': 'slorpReply' in json.dumps(body)})
        status = 400 if tag and 'FAIL' in tag else 500 if tag and 'E500' in tag else None
        if status:
            data = json.dumps({'error': {'message': f'Fixture {status} for {tag}', 'type': 'invalid_request_error'}}).encode()
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        try:
            self.stream(body, tag, called, last)
        except (BrokenPipeError, ConnectionResetError):
            pass  # A held answer is cut off when its execution is interrupted.

    def stream(self, body, tag, called, last):
        def chunk(delta=None, finish=None, **extra):
            data = dict({'id': 'chatcmpl-gate', 'object': 'chat.completion.chunk', 'created': int(time.time()),
                         'model': body.get('model', 'fixture'),
                         'choices': [] if delta is None else [{'index': 0, 'delta': delta, 'finish_reason': finish}]}, **extra)
            self.wfile.write(('data: ' + json.dumps(data) + '\n\n').encode())
            self.wfile.flush()
        usage = {'prompt_tokens': 12, 'completion_tokens': 3, 'total_tokens': 15}
        chunk({'role': 'assistant', 'content': ''})
        if tag is None:
            chunk({'content': last if 'summar' in last.lower() or 'checkpoint' in last.lower() else 'Untagged fixture answer.'})
            chunk({}, 'stop')
        elif 'FILTER' in tag:
            chunk({'content': f'Filtered {tag}'})
            chunk({}, 'content_filter')
        elif 'EMPTY' in tag or 'TOOL' in tag and called:
            chunk({}, 'stop')
        elif 'TOOL' in tag:
            chunk({'content': f'Before the tool for {tag}.'})
            chunk({'tool_calls': [{'index': 0, 'id': 'call_gate', 'type': 'function', 'function': {
                'name': 'glob', 'arguments': json.dumps({'pattern': '*.none'})}}]})
            chunk({}, 'tool_calls')
        else:
            chunk({'content': half(tag)})
            if 'HOLD' in tag:
                held, release = self.server.gate(tag)
                held.set()
                release.wait(90)
            chunk({'content': answer(tag)[len(half(tag)):]})
            chunk({}, 'stop')
            if 'FULL' in tag:
                usage = {'prompt_tokens': 31000, 'completion_tokens': 3, 'total_tokens': 31003}
        chunk(usage=usage)
        self.wfile.write(b'data: [DONE]\n\n')
        self.wfile.flush()


class Probe:
    """The probe plugin's records, read as they are appended."""

    def __init__(self, path):
        self.path, self.offset, self.found = path, 0, []

    def __call__(self, *types):
        if self.path.exists():
            with self.path.open('rb') as file:
                file.seek(self.offset)
                data = file.read()
            complete = data.rfind(b'\n') + 1
            self.found.extend(json.loads(line) for line in data[:complete].splitlines())
            self.offset += complete
        assert not any(r['type'] == 'failed' for r in self.found), [r for r in self.found if r['type'] == 'failed']
        return [r for r in self.found if not types or r['type'] in types]


def lifecycle():
    spec = importlib.util.spec_from_file_location('lifecycle_smoke', Path(__file__).with_name('lifecycle-smoke.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n', 1)[0])
    parser.add_argument('--retries', action='store_true', help='also wait out the retries of a model\'s 500, about 90 seconds')
    args = parser.parse_args()
    executable = shutil.which('opencode')
    assert executable, 'OpenCode 2.4.1 must be installed'
    repo = Path(__file__).resolve().parents[2]
    with workspace() as temporary:
        root = Path(temporary).resolve()
        env = environment(root)
        opencode = version(executable, root, env)
        binary = root/'slorp'
        subprocess.run(['go', 'build', '-o', str(binary), '.'], cwd=repo, check=True)
        model = Model()
        out, orders = root/'probe.jsonl', root/'chase.json'
        probe, project = root/'probe', root/'project'
        probe.mkdir()
        project.mkdir()
        (probe/'package.json').write_text(json.dumps({'name': 'slorp-turn-gate', 'type': 'module', 'main': 'index.js'}))
        (probe/'index.js').write_text(PROBE)
        config = model_config(f'http://127.0.0.1:{model.server_port}')
        config['providers']['mock']['models']['big'] = {'name': 'Big', 'limit': {'context': 2_000_000, 'output': 1000}}
        config['permissions'] = [{'action': '*', 'resource': '*', 'effect': 'allow'}]
        config['plugins'] = [{'package': str(probe), 'options': {'out': str(out), 'chase': str(orders)}}]
        (root/'config/opencode/opencode.json').write_text(json.dumps(config))
        subprocess.run(['git', 'init', '--quiet', str(project)], env=env, cwd=root, check=True)
        location = '?' + urllib.parse.urlencode({'location[directory]': str(project)})
        records = Probe(out)
        trees = lifecycle().ProcessTrees()
        slorp = f'http://127.0.0.1:{port()}'
        log = (root/'processes.log').open('w')
        service = subprocess.Popen([str(binary), '-addr', slorp.removeprefix('http://'), '-data', str(root/'slorp-data'),
                                    '-claude', str(root/'no-claude'), '-codex', '', '-opencode', executable, '-go', '', '-llm', ''],
                                   cwd=root, env=env, stdout=log, stderr=log, start_new_session=True)
        trees.add(service)

        def events(sid, *types):
            return [r['event'] for r in records('event') if r['event'].get('data', {}).get('sessionID') == sid
                    and (not types or r['event']['type'] in types)]

        def heard(event):
            return next(r['at'] for r in records('event') if r['event']['id'] == event['id'])

        def runtime(sid):
            return next(r['pid'] for r in records('event') if r['event'].get('data', {}).get('sessionID') == sid)

        def opencode_api(sid, path, body=None):
            pid = runtime(sid)
            info = wait_for(lambda: next((r for r in records('native') if r['pid'] == pid), None))
            return native(info['url'], path + location, body, password=info['password'])

        def ends(sid):
            return events(sid, *ENDS)

        def ended(sid, count, seconds=60):
            wait_for(lambda: len(ends(sid)) >= count, seconds)
            return ends(sid)[count - 1]

        def since(sid, count):
            """The seq of the session's count-th end, or -1 before its first."""
            return seq(ends(sid)[count - 1]) if count else -1

        def read(end, why=None):
            return wait_for(lambda: next((r for r in records('read') if r['eventID'] == end['id'] and r['why'] == (why or end['type'])), None))

        def execution(messages, end):
            """The messages of the execution end closed: those after the idle record before its own."""
            at = next(i for i, m in enumerate(messages) if m['id'] == 'msg_' + end['id'].removeprefix('evt_'))
            idle = messages[at]
            assert idle['type'] == 'idle' and idle['outcome'] == end['type'].rsplit('.', 1)[1], (idle, end)
            previous = max((i for i, m in enumerate(messages[:at]) if m['type'] == 'idle'), default=-1)
            return messages[previous + 1:at]

        def turn(end):
            found = read(end)
            assert 'messages' in found, found
            return execution(found['messages'], end)

        def shown(sid):
            return next((s for s in request(slorp, '/api/sessions')['sessions'] if s['id'] == sid), None)

        def until(sid, what, ok, seconds=30):
            last = {}

            def check():
                last['s'] = shown(sid)
                return last['s'] is not None and ok(last['s'])
            try:
                wait_for(check, seconds)
            except AssertionError:
                raise AssertionError(f'{what}: {json.dumps(last.get("s"), ensure_ascii=False)[:3000]}') from None
            return last['s']

        def filed(sid, end, outcome, replies=(), joined=False):
            """The end Slorp files for the execution end closed, as the plugin told it.

            Slorp shows it under the idle record's id with its outcome, the ids of Slorp's
            messages it took and whether it was joined, and without its text; every
            snapshot that tells of it tells the same, at the idle record's time.
            """
            turn = 'msg_' + end['id'].removeprefix('evt_')
            s = until(sid, f'Slorp to file the end of {turn}', lambda s: any(e['turn'] == turn for e in s.get('ends') or []))
            shown_end = next(e for e in s['ends'] if e['turn'] == turn)
            assert (shown_end['outcome'], shown_end.get('replies', []), shown_end.get('joined', False)) == (outcome, list(replies), joined), \
                (shown_end, outcome, replies, joined)
            assert 'prompt' not in shown_end and 'answer' not in shown_end, shown_end
            told = [e for r in records('fetch') if r['pid'] == runtime(sid) and (r.get('body') or {}).get('snapshot')
                    for e in r['body']['snapshot'].get('ends') or [] if e['turn'] == turn]
            assert told and all(e == told[0] for e in told), told
            ms = next(m for m in read(end)['messages'] if m['id'] == turn)['time']['created']
            at = datetime.fromtimestamp(ms // 1000, timezone.utc).strftime('%Y-%m-%dT%H:%M:%S') + f'.{ms % 1000:03d}Z'
            assert told[0]['at'] == at, (told[0], ms)
            return told[0]

        def head(text):
            return text.strip()[:8000]

        def start(prompt, name, model_name='mock/fixture'):
            return request(slorp, '/api/sessions', {'agent': 'opencode', 'dir': str(project), 'prompt': prompt, 'name': name,
                                                    'model': model_name, 'requestId': str(uuid.uuid4())}, timeout=120)['sessionId']

        replied = []

        def reply(sid, text):
            queued = request(slorp, f'/api/sessions/{sid}/reply', {'text': text})
            assert queued['state'] == 'queued' and queued['text'] == text, queued
            replied.append(queued['id'])
            return queued

        def submitted(sid, text):
            return wait_for(lambda: next((r for r in records('prompt') if r['sessionID'] == sid and r['text'] == text), None))

        def exchange(sid, text, first=False):
            """Reply through Slorp after the session's execution has ended, or start it, and check the execution that follows."""
            stored = text.strip() if first else text
            tag = TAG.findall(text)[0]
            before = len(ends(sid))
            queued = None if first else reply(sid, text)
            hook = submitted(sid, stored)
            end = ended(sid, before + 1)
            assert end['type'] == 'session.execution.succeeded' and end['data'] == {'sessionID': sid}, end
            mine = [e for e in events(sid) if since(sid, before) < seq(e) <= seq(end)]
            kinds = [e['type'] for e in mine if e['type'] in ('session.inbox.enqueued', 'session.execution.started', 'session.inbox.delivered', *ENDS)]
            assert kinds == ['session.inbox.enqueued', 'session.execution.started', 'session.inbox.delivered', end['type']], kinds
            enqueued = next(e for e in mine if e['type'] == 'session.inbox.enqueued')
            delivered = next(e for e in mine if e['type'] == 'session.inbox.delivered')
            assert enqueued['data']['inboxID'] == delivered['data']['inboxID'] == hook['messageID'], (enqueued, delivered, hook)
            assert enqueued['data']['item']['payload']['text'] == stored and hook['delivery'] == 'steer', (enqueued, hook)
            messages = turn(end)
            assert len(messages) == 2, messages
            assert [(m['type'], said(m)) for m in messages] == [('user', stored), ('assistant', answer(tag))], messages
            assert messages[0]['id'] == hook['messageID'], (messages[0], hook)
            assert messages[1]['finish'] == 'stop' and messages[1]['time'].get('completed'), messages[1]
            assert [r['user'] for r in model.asked(tag)] == [stored], model.asked(tag)
            s = until(sid, f'Slorp to show {tag} answered', lambda s: s['status'] == 'idle' and s['lastReply'] == answer(tag)
                      and s['lastPrompt'] == shown_prompt(stored))
            if queued:
                assert [r['state'] for r in s['replies'] if r['id'] == queued['id']] == ['delivered'], s['replies']
            assert hook.get('metadata') == ({'slorpReply': queued['id']} if queued else None), hook
            told = filed(sid, end, 'answered', [queued['id']] if queued else [])
            assert (told['prompt'], told['answer']) == (head(stored), answer(tag)), told
            return hook['messageID'], s

        try:
            wait_for(lambda: request(slorp, '/api/sessions').get('plugins', {}).get('opencode'), seconds=30)

            sid = start(FIRST, 'Turn gate')
            ids = [exchange(sid, FIRST, first=True)[0]]
            polled = {r['n'] for r in records('fetch') if r['pid'] == runtime(sid) and r['url'].endswith('/api/bridge/poll')}
            assert any(r['n'] in polled and r.get('status') == 200 for r in records('fetched') if r['pid'] == runtime(sid)), \
                'The probe does not see the bridge\'s requests'
            print('PASS: U2 (plugin) a first prompt is stored, hooked and sent as Slorp passes it, which is trimmed of '
                  'leading and trailing whitespace and carries no metadata when Slorp names no message', flush=True)
            print('PASS: (plugin) the first execution of a session Slorp started is filed as answered, under its idle record\'s '
                  'id, with no reply, its prompt and its answer', flush=True)

            shown_texts = {}
            for key, text in TEXTS.items():
                message_id, shown_texts[key] = exchange(sid, text)
                ids.append(message_id)
            assert len(set(ids)) == len(ids), ids
            print(f'PASS: U1 {len(TEXTS)} replies queued through Slorp after an execution ended were each claimed, delivered '
                  'and began one execution of their own: inbox enqueued, execution started, inbox delivered, succeeded', flush=True)
            print('PASS: U2 each reply is stored, hooked and sent to the model exactly as written, a leading /, @, # or ! '
                  'included; the hook\'s messageID is both inbox events\' inboxID and the stored message\'s id', flush=True)
            print('PASS: (plugin) each reply is submitted with its id in metadata, and its execution is filed as answered, '
                  'naming that reply, with the prompt trimmed and cut at 8,000 runes and the answer', flush=True)
            long = shown_texts['long']['lastPrompt']
            assert len(long) == 6003 and long.endswith('�') and TEXTS['long'].startswith(long[:-1]), (len(long), long[-3:])
            assert shown_texts['blank']['lastPrompt'] == TEXTS['blank'].strip()
            print(f'PASS: U2 (plugin) LastPrompt is the text trimmed and cut at 8,000 UTF-16 units: the 12,011-rune message '
                  f'shows {len(long)} runes, the last U+FFFD', flush=True)

            for e in events(sid, 'session.execution.started', *ENDS):
                assert set(e['data']) <= {'sessionID', 'error', 'reason'}, e
            starts = {e['id'] for e in events(sid, 'session.execution.started')}
            assert not starts & {'evt_' + m['id'].removeprefix('msg_') for m in read(ends(sid)[-1])['messages']}
            print('PASS: U4 an execution has no id: its events carry only sessionID, and of it only its end is in the '
                  'transcript, as an idle record whose id is the end event\'s with msg_ for evt_', flush=True)

            for delivery in ('steer', 'queue'):
                held, release = model.gate(f'q1{delivery}-HOLD')
                before = len(ends(sid))
                joined = [reply(sid, f'tg:q1{delivery}-HOLD held')['id']]
                assert held.wait(30), 'The held model was never asked'
                second = f'tg:q2{delivery} sent while the first runs'
                if delivery == 'steer':
                    joined.append(reply(sid, second)['id'])
                else:
                    opencode_api(sid, f'/api/session/{sid}/prompt', {'text': second, 'delivery': 'queue'})
                assert submitted(sid, second)['delivery'] == delivery
                release.set()
                end = ended(sid, before + 1)
                time.sleep(1)
                assert len(ends(sid)) == before + 1 and end['type'] == 'session.execution.succeeded', ends(sid)[before:]
                assert len([e for e in events(sid, 'session.execution.started') if seq(e) > since(sid, before)]) == 1
                assert [(m['type'], said(m)) for m in turn(end)] == [
                    ('user', f'tg:q1{delivery}-HOLD held'), ('assistant', answer(f'q1{delivery}-HOLD')),
                    ('user', second), ('assistant', answer(f'q2{delivery}'))], turn(end)
                until(sid, f'Slorp to show the {delivery} execution', lambda s: s['status'] == 'idle' and s['lastPrompt'] == second
                      and s['lastReply'] == answer(f'q2{delivery}'))
                told = filed(sid, end, 'answered', joined, joined=True)
                assert (told['prompt'], told['answer']) == (f'tg:q1{delivery}-HOLD held', answer(f'q2{delivery}')), told
            print('PASS: U1 a reply submitted while an execution runs, steered (as the plugin submits it) or queued, joins it: '
                  'one start, one end, two user messages', flush=True)
            print('PASS: U2 (plugin) Slorp then shows only the second prompt and its answer, and files one end, joined, naming '
                  'each reply of Slorp\'s it took (both when steered, the first when the second was queued from OpenCode), with '
                  'the first prompt and the second answer', flush=True)

            held, release = model.gate('c1-HOLD')
            orders.write_text(json.dumps({'sessionID': sid, 'text': 'tg:c2 right behind'}))
            before = len(ends(sid))
            c1 = reply(sid, 'tg:c1-HOLD chased')
            assert held.wait(30), 'The held model was never asked'
            release.set()
            end = ended(sid, before + 1)
            behind = wait_for(lambda: next((r for r in records('read') if r['why'] == 'chase' and r['sessionID'] == sid), None))
            chased = next(r for r in records('chased') if r['sessionID'] == sid)['sent']
            assert ended(sid, before + 2)['type'] == 'session.execution.succeeded'
            started = [e for e in events(sid, 'session.execution.started') if seq(e) > seq(end)]
            assert started and seq(started[0]) < since(sid, before + 2), started
            messages = behind['messages']
            closed = next(i for i, m in enumerate(messages) if m['id'] == 'msg_' + end['id'].removeprefix('evt_'))
            assert [(m['type'], said(m)) for m in execution(messages, end)] == [
                ('user', 'tg:c1-HOLD chased'), ('assistant', answer('c1-HOLD'))], messages
            after = [m for m in messages[closed + 1:] if m['type'] == 'user']
            assert after and after[0] == messages[closed + 1] and [m['id'] for m in after] == [chased['id']], messages[closed:]
            assert chased['payload']['text'] == 'tg:c2 right behind' and chased['id'].startswith('msg_'), chased
            pid = runtime(sid)
            bridged = {r['n']: r['body'] for r in records('fetched') if r['pid'] == pid and r.get('body')}
            reads = [bridged[r['n']]['data'] for r in records('fetch') if r['pid'] == pid and r['n'] in bridged
                     and r['url'].endswith('limit=100&order=asc') and heard(end) <= r['at'] <= heard(ends(sid)[before + 1])]
            told = [r['body']['snapshot'] for r in records('fetch') if r['pid'] == pid and r['url'].endswith('/api/bridge/event')
                    and r['body'].get('type') == 'snapshot' and heard(end) <= r['at'] <= heard(ends(sid)[before + 1])]
            last_users = ['c2' if [m for m in data if m['type'] == 'user'][-1]['id'] == chased['id'] else 'c1' for data in reads]
            c1_turn = 'msg_' + end['id'].removeprefix('evt_')
            print(f'NOTE: (plugin) between the two ends the bridge read the whole transcript {len(reads)} times, its last user '
                  f'message being {last_users}, and sent Slorp {len(told)} snapshots, of which '
                  f'{sum(any(e["turn"] == c1_turn for e in s.get("ends") or []) for s in told)} told it c1 had ended', flush=True)
            c1_end, c2_end = filed(sid, end, 'answered', [c1['id']]), filed(sid, ends(sid)[before + 1], 'answered')
            assert (c1_end['prompt'], c1_end['answer'], c2_end['prompt'], c2_end['answer']) == (
                'tg:c1-HOLD chased', answer('c1-HOLD'), 'tg:c2 right behind', answer('c2')), (c1_end, c2_end)
            print(f'PASS: (plugin) both executions, ending {heard(ends(sid)[before + 1]) - heard(end)} ms apart, are filed: c1 naming '
                  'its reply, and c2, submitted from OpenCode, naming none', flush=True)
            print('PASS: U4 a prompt submitted the moment an execution succeeds begins the next execution; a read after the end '
                  'holds the ended execution\'s messages before its idle record and the next user message after it', flush=True)
            print('PASS: U2 ctx.session.prompt resolves to the submitted message, with the id it is stored and delivered under', flush=True)

            scripted = {'FAIL1': ('failed', ''), 'FILTER1': ('refused', 'Filtered FILTER1'), 'EMPTY1': ('answered', ''), 'TOOL1': ('answered', '')}
            for tag, (outcome, said_last) in scripted.items():
                before = len(ends(sid))
                queued = reply(sid, f'tg:{tag} scripted')
                end = ended(sid, before + 1)
                time.sleep(1)
                assert len(ends(sid)) == before + 1, ends(sid)[before:]
                messages = turn(end)
                assert (messages[0]['type'], said(messages[0])) == ('user', f'tg:{tag} scripted'), messages
                steps = [(m['type'], said(m), m['finish']) for m in messages[1:]]
                if tag == 'FAIL1':
                    assert end['type'] == 'session.execution.failed', end
                    assert end['data']['error']['type'] == 'provider.invalid-request' and end['data']['error']['status'] == 400, end
                    assert not [e for e in events(sid, 'session.retry.scheduled') if seq(e) > since(sid, before)]
                    assert steps == [('assistant', '', 'error')], messages
                    s = until(sid, 'Slorp to show the failure', lambda s: s['status'] == 'failed')
                    assert s['waitingFor'] == 'Fixture 400 for FAIL1' and s['lastReply'] == '', s
                elif tag == 'FILTER1':
                    assert end['type'] == 'session.execution.failed', end
                    assert end['data']['error'] == {'type': 'provider.content-filter', 'message': 'Provider blocked the response'}, end
                    assert steps == [('assistant', 'Filtered FILTER1', 'content-filter')], messages
                    assert read(end)['messages'][-1]['error'] == end['data']['error']
                    s = until(sid, 'Slorp to show the filtered answer', lambda s: s['status'] == 'failed' and s['lastPrompt'] == 'tg:FILTER1 scripted')
                    assert s['waitingFor'] == 'Provider blocked the response' and s['lastReply'] == 'Filtered FILTER1', s
                elif tag == 'EMPTY1':
                    assert end['type'] == 'session.execution.succeeded' and steps == [('assistant', '', 'stop')], (end, messages)
                    until(sid, 'Slorp to show no answer', lambda s: s['status'] == 'idle' and s['lastPrompt'] == 'tg:EMPTY1 scripted'
                          and s['lastReply'] == '')
                else:
                    assert end['type'] == 'session.execution.succeeded', end
                    assert steps == [('assistant', 'Before the tool for TOOL1.', 'tool-calls'), ('assistant', '', 'stop')], messages
                    assert any(c['type'] == 'tool' for c in messages[1]['content']), messages[1]
                    until(sid, 'Slorp to show the earlier text', lambda s: s['status'] == 'idle' and s['lastPrompt'] == 'tg:TOOL1 scripted'
                          and s['lastReply'] == 'Before the tool for TOOL1.')
                told = filed(sid, end, outcome, [queued['id']])
                assert (told['prompt'], told['answer']) == (f'tg:{tag} scripted', said_last), told
            print('PASS: U4 a model\'s 400 is heard once, unretried, as session.execution.failed carrying the provider\'s error; '
                  'the read holds an empty assistant message finished "error"; Slorp shows failed with no answer, and (plugin) '
                  'files the execution as failed, naming its reply, with no answer', flush=True)
            print('PASS: U4 a content filter\'s stop is heard once, as session.execution.failed with provider.content-filter; '
                  'the read holds what was written before it, finished "content-filter", which Slorp shows as the answer; '
                  '(plugin) Slorp files the execution as refused, with that answer', flush=True)
            print('PASS: U4/U5 an execution whose model writes nothing ends succeeded; Slorp shows no answer, not the last '
                  'execution\'s, and (plugin) files it as answered with no answer', flush=True)
            print('PASS: U5 when the last message is empty after a tool call, the execution\'s text is in its earlier '
                  'assistant message; (plugin) Slorp shows that text as the answer, and files the execution as answered with '
                  'no answer, the last message\'s', flush=True)

            held, release = model.gate('i1-HOLD')
            before = len(ends(sid))
            queued = reply(sid, 'tg:i1-HOLD interrupted')
            assert held.wait(30), 'The held model was never asked'
            wait_for(lambda: [e for e in events(sid, 'session.text.started') if seq(e) > since(sid, before)])
            time.sleep(.5)
            assert opencode_api(sid, f'/api/session/{sid}/interrupt', {}) == {'interrupted': True}
            end = ended(sid, before + 1)
            release.set()
            time.sleep(1)
            assert len(ends(sid)) == before + 1 and end['type'] == 'session.execution.interrupted', ends(sid)[before:]
            assert end['data'] == {'sessionID': sid, 'reason': 'user'}, end
            failed = [e for e in events(sid, 'session.step.failed') if since(sid, before) < seq(e) < seq(end)]
            assert [e['data']['error'] for e in failed] == [{'type': 'aborted', 'message': 'Step interrupted'}], failed
            messages = turn(end)
            assert [(m['type'], said(m), m.get('finish')) for m in messages] == [
                ('user', 'tg:i1-HOLD interrupted', None), ('assistant', half('i1-HOLD'), 'error')], messages
            until(sid, 'Slorp to show the interrupted execution', lambda s: s['status'] == 'idle' and s['lastReply'] == half('i1-HOLD'))
            told = filed(sid, end, 'interrupted', [queued['id']])
            assert (told['prompt'], told['answer']) == ('tg:i1-HOLD interrupted', half('i1-HOLD')), told
            exchange(sid, 'tg:i2 after the interrupt')
            print('PASS: U4 an interrupt is heard once, as session.execution.interrupted with reason "user"; the read holds the '
                  'half-written answer finished "error", which Slorp shows as the answer and (plugin) files as the answer of '
                  'an interrupted execution naming its reply; the next reply runs', flush=True)

            chosen, marker = 'msg_turngate_' + uuid.uuid4().hex, 'r-' + uuid.uuid4().hex[:8]
            before = len(ends(sid))
            sent = opencode_api(sid, f'/api/session/{sid}/prompt', {'text': 'tg:id1 chosen id', 'id': chosen, 'metadata': {'slorpReply': marker}})
            assert sent['id'] == chosen and sent['payload']['metadata'] == {'slorpReply': marker}, sent
            hook = submitted(sid, 'tg:id1 chosen id')
            assert hook['messageID'] == chosen and hook['metadata'] == {'slorpReply': marker}, hook
            end = ended(sid, before + 1)
            inbox = [e['data']['inboxID'] for e in events(sid, 'session.inbox.enqueued', 'session.inbox.delivered') if seq(e) > since(sid, before)]
            assert inbox == [chosen, chosen], inbox
            messages = turn(end)
            assert [(m['type'], m['id'], m.get('metadata')) for m in messages[:1]] == [('user', chosen, {'slorpReply': marker})], messages
            assert [r['metadata'] for r in model.asked('id1')] == [False], model.asked('id1')
            told = filed(sid, end, 'answered', [marker])
            assert (told['prompt'], told['answer']) == ('tg:id1 chosen id', answer('id1')), told
            again = opencode_api(sid, f'/api/session/{sid}/prompt', {'text': 'tg:id2 the same id again', 'id': chosen})
            assert (again['id'], again['payload']) == (sent['id'], sent['payload']), (again, sent)
            woken = ended(sid, before + 2, seconds=20)
            assert woken['type'] == 'session.execution.succeeded' and turn(woken) == [], turn(woken)
            assert not model.asked('id2') and not [r for r in records('prompt') if r['text'] == 'tg:id2 the same id again']
            told = filed(sid, woken, 'answered')
            assert (told['prompt'], told['answer']) == ('', ''), told
            print('PASS: U2 a prompt can carry an id of the caller\'s choosing (msg_...) and metadata: the id is the inboxID, '
                  'the hook\'s messageID and the stored id; the metadata is stored with it and never sent to the model; '
                  '(plugin) its execution is filed naming the id the metadata gives', flush=True)
            print('PASS: U4 the same id again is answered with the first message and stores nothing, but wakes an execution '
                  'with no messages that ends succeeded; (plugin) it is filed as answered, naming nothing, with no prompt '
                  'and no answer', flush=True)

            previous = until(sid, 'Slorp to settle on the chosen-id prompt', lambda s: s['status'] == 'idle'
                             and s['lastPrompt'] == 'tg:id1 chosen id' and s['lastReply'] == answer('id1'))
            before = len(ends(sid))
            compaction = opencode_api(sid, f'/api/session/{sid}/compact', {})
            assert compaction['type'] == 'compaction', compaction
            end = ended(sid, before + 1)
            assert end['type'] == 'session.execution.succeeded', end
            kinds = [e['type'] for e in events(sid, 'session.execution.started', 'session.compaction.started', 'session.compaction.ended',
                                               'session.compaction.failed') if since(sid, before) < seq(e) <= seq(end)]
            assert kinds == ['session.execution.started', 'session.compaction.started', 'session.compaction.ended'], kinds
            assert [(m['type'], m['id']) for m in turn(end)] == [('compaction', compaction['id'])], turn(end)
            time.sleep(3)
            s = shown(sid)
            assert (s['status'], s['lastPrompt'], s['lastReply']) == ('idle', previous['lastPrompt'], previous['lastReply']), s
            told = filed(sid, end, 'answered')
            assert (told['prompt'], told['answer']) == ('', ''), told
            print('PASS: U4/U7 a manual compaction is an execution no user message began, and ends succeeded; its read holds '
                  'only the compaction record; (plugin) Slorp goes on showing the previous prompt and answer, and files the '
                  'execution as answered, naming nothing', flush=True)

            exchange(sid, 'tg:k1-FULL nearly full')
            before = len(ends(sid))
            queued = reply(sid, 'tg:k2 after a full context')
            end = ended(sid, before + 1)
            assert end['type'] == 'session.execution.succeeded', end
            auto = [e['data']['reason'] for e in events(sid, 'session.compaction.started') if seq(e) > since(sid, before)]
            assert auto == ['auto'], auto
            assert [(m['type'], said(m)) for m in turn(end)] == [
                ('user', 'tg:k2 after a full context'), ('compaction', ''), ('assistant', answer('k2'))], turn(end)
            told = filed(sid, end, 'answered', [queued['id']])
            assert (told['prompt'], told['answer']) == ('tg:k2 after a full context', answer('k2')), told
            print('PASS: U7 an automatic compaction runs inside the execution of the prompt that found the context full, '
                  'between its user message and its answer; (plugin) the execution is filed with its reply and answer', flush=True)

            pid = runtime(sid)
            assert {r['event']['data']['sessionID'] for r in records('event') if r['pid'] == pid
                    and r['event']['type'] in ('session.created', 'session.forked')} == {sid}
            assert opencode_api(sid, f'/api/session/{sid}')['id'] == sid and shown(sid)['id'] == sid
            print(f'PASS: U7 the session kept its id through {len(ends(sid))} executions and both compactions; no other '
                  'session was created or forked in its runtime', flush=True)

            runes, bigs = {}, []
            for key, text in (('ascii', 'tg:u6-ascii ' + 'x' * (BIG - 12)), ('multibyte', 'tg:u6-multi ' + '日' * ((BIG - 12) // 3) + 'xx')):
                assert len(text.encode()) == BIG, len(text.encode())
                tag = TAG.findall(text)[0]
                big = start(text, f'Big {key}', 'mock/big')
                bigs.append(big)
                submitted(big, text)
                end = ended(big, 1)
                assert end['type'] == 'session.execution.succeeded', end
                assert [(m['type'], said(m)) for m in turn(end)] == [('user', text), ('assistant', answer(tag))]
                assert [r['user'] for r in model.asked(tag)] == [text]
                until(big, 'Slorp to show the big prompt', lambda s: s['status'] == 'idle' and s['lastPrompt'] == text[:8000])
                told = filed(big, end, 'answered')
                assert (told['prompt'], told['answer']) == (head(text), answer(tag)), (told['prompt'][:40], told['answer'])
                runes[key] = len(text)
                assert request(slorp, f'/api/sessions/{big}/stop', {}, timeout=60) is True
            try:
                request(slorp, '/api/sessions', {'agent': 'opencode', 'dir': str(project), 'prompt': 'z' * (BIG + 1), 'model': 'mock/big'})
                raise AssertionError('Slorp started a session with a first prompt over 200,000 bytes')
            except AssertionError as error:
                assert 'HTTP 400: prompt is too long' in str(error), error
            print(f'PASS: U6 first prompts of 200,000 bytes ({runes["ascii"]:,} and {runes["multibyte"]:,} runes) start a session '
                  'and reach the model whole; (plugin) Slorp refuses 200,001 bytes with 400 "prompt is too long"', flush=True)

            fails = start('tg:FAIL0 the first prompt fails', 'Fails first')
            end = ended(fails, 1)
            assert end['type'] == 'session.execution.failed', end
            told = filed(fails, end, 'failed')
            assert (told['prompt'], told['answer']) == ('tg:FAIL0 the first prompt fails', ''), told
            time.sleep(4)
            print(f'NOTE: (plugin) a first execution that failed before the bridge\'s first request shows in Slorp as '
                  f'{shown(fails)["status"]!r}', flush=True)
            assert request(slorp, f'/api/sessions/{fails}/stop', {}, timeout=60) is True
            gaps = []
            for first in (sid, *bigs, fails):
                pid = runtime(first)
                bridged = min((r['at'] for r in records('fetch') if r['pid'] == pid), default=None)
                gaps.append(None if bridged is None else bridged - heard(ends(first)[0]))
            print(f'NOTE: (plugin) the first execution of each session Slorp started ended this many ms before its bridge '
                  f'made any request, of Slorp or of the transcript: {gaps}', flush=True)
            early = sum(gap is not None and gap > 0 for gap in gaps)
            assert early, gaps
            print(f'PASS: (plugin) the first execution of each of the {len(gaps)} sessions Slorp started is filed, {early} of '
                  'them having ended before their bridge made any request; the one that failed is filed as failed', flush=True)

            stopped = start('tg:s1-HOLD stopped', 'Stopped')
            held, release = model.gate('s1-HOLD')
            assert held.wait(30), 'The held model was never asked'
            until(stopped, 'Slorp to hear the held execution', lambda s: s['status'] == 'working' and s['lastPrompt'] == 'tg:s1-HOLD stopped')
            pid = runtime(stopped)
            at = time.time() * 1000
            sent = {r['n']: r['at'] for r in records('fetch') if r['pid'] == pid and '/api/bridge/' in r['url']}
            assert any(r['n'] in sent and sent[r['n']] < at and 200 <= r.get('status', 0) < 300 for r in records('fetched')
                       if r['pid'] == pid), 'The probe saw nothing of the stopped session\'s bridge before Stop'
            assert request(slorp, f'/api/sessions/{stopped}/stop', {}, timeout=60) is True
            release.set()
            wait_for(lambda: shown(stopped) is None)
            time.sleep(2)
            assert [r for r in records('event') if r['pid'] == pid and r['at'] > at and r['event']['type'] == 'location.shutdown'], \
                'The probe\'s subscription heard nothing after Stop'
            assert not events(stopped, *ENDS, 'session.step.failed'), [e['type'] for e in events(stopped)]
            late = [r for r in records('fetch') if r['pid'] == pid and '/api/bridge/' in r['url'] and r['at'] > at]
            assert not [r for r in records('fetched') if r['pid'] == pid and r['n'] in {x['n'] for x in late}
                        and 200 <= r.get('status', 0) < 300], late
            partial = [e['data']['text'] for e in events(stopped, 'session.text.ended')]
            exported = subprocess.run([executable, 'session', 'export', '--standalone', stopped], cwd=project, env=env,
                                      text=True, capture_output=True, timeout=60)
            assert exported.returncode == 0, exported.stderr
            record = json.loads(exported.stdout)
            assert record['info']['outcome'] == 'interrupted', record['info']
            assert [(m['type'], said(m), m.get('finish'), m.get('outcome')) for m in record['messages']] == [
                ('user', 'tg:s1-HOLD stopped', None, None), ('assistant', half('s1-HOLD'), 'error', None),
                ('idle', '', None, 'interrupted')], record['messages']
            print('PASS: U4 Slorp\'s Stop, which fences the run before it interrupts, is not heard by a plugin: the runtime\'s '
                  f'plugins hear location.shutdown and no end or failed step (text ended: {partial}), the bridge sends nothing '
                  f'that is taken ({len(late)} tried), and the native record ends interrupted with the half-written answer', flush=True)

            if args.retries:
                retried = start('tg:r0 first', 'Retried')
                ended(retried, 1)
                queued = reply(retried, 'tg:E500 a server error')
                end = ended(retried, 2, seconds=180)
                retries = [e['data'] for e in events(retried, 'session.retry.scheduled')]
                assert [r['attempt'] for r in retries] == list(range(2, 12)), retries
                assert {r['error']['type'] for r in retries} == {'provider.internal'} and len(model.asked('E500')) == 11
                assert end['type'] == 'session.execution.failed' and end['data']['error']['status'] == 500, end
                assert len(ends(retried)) == 2 and [(m['type'], m['finish']) for m in turn(end)[1:]] == [('assistant', 'error')]
                assert filed(retried, end, 'failed', [queued['id']])['answer'] == ''
                print(f'PASS: U4 a model\'s 500 is retried {len(retries)} times, session.retry.scheduled each time, and is then '
                      f'heard once as session.execution.failed, {(heard(end) - heard(ends(retried)[0])) / 1000:.0f} s after the '
                      'previous end; (plugin) it is filed as failed', flush=True)
            hooked = {r['metadata']['slorpReply'] for r in records('prompt') if (r.get('metadata') or {}).get('slorpReply')}
            assert set(replied) <= hooked and not any(r['metadata'] for r in model.records), (replied, hooked)
            print(f'PASS: (plugin) each of the {len(replied)} replies Slorp delivered was submitted with its id in metadata, '
                  'and no model request carried any', flush=True)
            print(f'PASS: {opencode}; {len(model.records)} loopback model requests; no account and no other model configured', flush=True)
        except BaseException:
            log.flush()
            print('=== Process logs (last 40 lines) ===\n' + '\n'.join((root/'processes.log').read_text().splitlines()[-40:]), flush=True)
            raise
        finally:
            model.close()
            try:
                stop(service)
                for group in set(trees.remaining(service).values()):
                    try:
                        os.killpg(group, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                wait_for(lambda: not trees.remaining(service), seconds=10)
            finally:
                trees.close()
                log.close()


if __name__ == '__main__':
    main()
