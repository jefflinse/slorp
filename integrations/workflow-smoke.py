"""Slorp's workflows across real agent sessions: whole runs on loopback models, through one Slorp.

One Slorp built from this checkout, on a port of its own, has all three agents at once, each on a
loopback model and in a home of its own, so no account is used, nothing leaves this machine, and the
real homes (~/.claude, ~/.codex, OpenCode's configuration, ~/.slorp) and the Slorp on port 4747 play no
part. Claude Code runs as claude-code/slorp-smoke.py runs it (a home and settings of its own, this
checkout's plugin by -plugin, a loopback Anthropic-style model) and is interrupted as
claude-code/turn-gate.py does, by Esc in an attached terminal. OpenCode runs as opencode/turn-gate.py runs
it (isolated configuration, a loopback chat-completions model, Slorp's managed runtime, a probe plugin to
tell the runtime's address and password for the interrupt). Codex runs as codex/slorp-smoke.py runs it
(an isolated CODEX_HOME, a loopback Responses model, the daemon a plain `codex` terminal starts). Those
fixtures are loaded and used as they are; nothing in them is changed.

Everything is driven and asserted through Slorp's own HTTP API: profiles, phrases, handoffs and workflows
are saved with POST /api/..., a run is begun with POST /api/runs (or from a session with POST
/api/runs/from), followed with GET /api/runs/{id}, answered with its held/latest/stop routes, and each
session's turn ends (`ends`) are read from /api/sessions. What
each model was sent is what its fixture recorded. The models are scripted by what they are asked: a prompt
carrying `wf:ROLE` is answered as that role (an implementer, a reviewer that asks for changes once and then
approves, or that never approves, or that names no verdict, or any other role with a line of its own), and
`gate:NAME` makes the answer stop half-way until the smoke lets it go.

What it proves, one PASS line for each:

- single: a one-node run on Claude Code starts a session, finishes, and its first message is tied to the
  session's first turn (Launch.Message);
- loop: the implementer (Claude Code) and the reviewer (OpenCode) go round once with changes and finish on
  an approval, unattended, each handoff arriving as rendered, every turn's end naming the run's message;
- limit: a reviewer that never approves holds the loop at its limit after two automatic sends, the run still
  running; sending what is held delivers it, and dropping the next one finishes the run;
- phrase: a response with no phrase holds as `phrase`, and answering it with one moves the run on;
- deep: a splitter, three reviewers on Claude Code, OpenCode and Codex and a gathering aggregator: the
  aggregator is started once, only after all three have ended, with all three reviews in the order of the
  workflow's edges;
- end: the loop with a success end "Approved" reached on the approval phrase through a closing handoff, and a
  failure end it never reaches: the run finishes `success` at Approved, its one `reached` holds the closing
  handoff filled in with the reviewer's whole last response (blank in /api/sessions), the ends count toward
  neither `sent` nor `delivered`, no model is asked anything after the approval, and the run's item says where
  it ended;
- end-incomplete: a reviewer that never approves, its way back to the implementer stopping after one send:
  the run finishes `incomplete` with no end and nothing reached, the edge named as lost at its limit, and its
  item says it ended without reaching an end;
- nowhere: a reviewer whose response no edge out of it waits on is held as `nowhere` with the run still running,
  sending it is refused, and routing it to the failure end finishes the run `failure` with the response as
  written and no edge, the item saying where it ended;
- interrupt-claude, interrupt-opencode, interrupt-codex: a turn interrupted the harness's own way (Esc in an
  attached terminal; OpenCode's interrupt; Codex's turn/interrupt) while its model is held half-way is not
  handed on to the Claude Code node after it, its node is stuck as `interrupted`, and Use Latest Response
  moves the run on with the text the session last said;
- stop: a run stopped while a node works delivers nothing afterwards, stops the working session and leaves
  a resting node's session open;
- begun: a Claude Code session started by hand cannot begin a run while a turn typed into it is under way, and
  once that turn has ended the loop begun from it as its implementer sends its latest response to the reviewer,
  sends nothing to the entry, brings each of the reviewer's findings back to that same session as a reply, and
  finishes, with no other Claude Code session started.

Usage: python3 integrations/workflow-smoke.py [--only NAME ...]. SLORP_SMOKE_KEEP=1 keeps the temporary
directory; SLORP_SMOKE_PATIENCE=0.3 waits a third as long for a run to move, to look at a failure sooner. A failure prints the run's JSON, the sessions of its nodes, what the models were asked and the
tail of Slorp's log.
"""

import argparse
import hashlib
from collections import namedtuple
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.dont_write_bytecode = True

HERE = Path(__file__).resolve().parent
REPO = HERE.parent
PLUGIN = REPO/'integrations/claude-code'


def load(name, path):
    """A module of another smoke's, loaded under a name of its own: two of them are called fixture."""
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


cc = load('workflow_smoke_claude', HERE/'claude-code/fixture.py')
cx = load('workflow_smoke_codex', HERE/'codex/fixture.py')
# lifecycle-smoke.py does `from smoke import ...`, so OpenCode's is loaded as smoke.
oc = load('smoke', HERE/'opencode/smoke.py')
lc = load('workflow_smoke_lifecycle', HERE/'opencode/lifecycle-smoke.py')

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
WAIT = 90
# A multiple of every wait on a run, for looking at a failure sooner.
PATIENCE = float(os.environ.get('SLORP_SMOKE_PATIENCE', '1'))
PIECES = 8
CHANGES, APPROVED = 'CHANGES REQUIRED', 'WORK APPROVED'


def first_id(run, node, n=1):
    """The id a run gives the nth message that starts a session for a node, as internal/workflow makes it."""
    return 'm' + hashlib.sha256(f'{run}\0{node}\0{n}'.encode()).hexdigest()[:16]


def passed(text):
    print('PASS:', text, flush=True)


# ---- what the models say -------------------------------------------------------------------------------

ROLE = re.compile(r'wf:([a-z][a-z0-9-]*)')
GATE = re.compile(r'gate:([A-Za-z0-9_]+)')
MODE = re.compile(r'mode:([a-z]+)')
Plan = namedtuple('Plan', 'role text gate')


def pieces(role):
    """What a gated answer is said in, a piece at a time."""
    return [f'{role} piece{n:02d} ' for n in range(PIECES)]


def half(role):
    return ''.join(pieces(role)[:PIECES//2]).strip()


def whole(role):
    return ''.join(pieces(role)).strip()


def plan(prompt):
    """What a scripted model says to a prompt, or None for one that is none of this smoke's.

    The role is named by `wf:ROLE`. An implementer says which version it made, after the last findings for
    a version it was handed; a reviewer reads the version it was shown, and asks for changes to the first,
    approves the second, or, with mode:strict, never approves, or, with mode:silent, names no verdict.
    With gate:NAME any role answers in pieces that stop half-way until the smoke releases NAME.
    """
    found = ROLE.search(prompt)
    if not found:
        return None
    role = found.group(1)
    gate = GATE.search(prompt)
    mode = (MODE.search(prompt) or [None, ''])[1]
    if gate:
        return Plan(role, whole(role), gate.group(1))
    if role == 'impl':
        last = re.findall(r'Findings for v(\d+)', prompt)
        return Plan(role, f'Implementation v{int(last[-1]) + 1 if last else 1} done.', None)
    if role == 'review':
        shown = (re.findall(r'Implementation v(\d+)', prompt) or ['0'])[-1]
        if mode == 'silent':
            return Plan(role, f'Findings for v{shown}: I have no verdict.', None)
        if mode == 'strict' or int(shown) < 2:
            return Plan(role, f'Findings for v{shown}: handle the error case.\n\n{CHANGES}', None)
        return Plan(role, f'Findings for v{shown}: all of it is handled.\n\n{APPROVED}', None)
    return Plan(role, f'Answer from {role}.', None)


class Turns:
    """What a model was asked, as the prompts of the requests that began a turn."""

    def __init__(self):
        self.turns = []
        self.mutex = threading.Lock()

    def note(self, p, prompt):
        with self.mutex:
            self.turns.append({'role': p.role, 'prompt': prompt, 'gate': p.gate, 'at': time.time()})

    def asked(self, role=None, tag=None):
        """The prompts asked, of a role or holding a tag."""
        with self.mutex:
            return [t['prompt'] for t in self.turns if (role is None or t['role'] == role) and (tag is None or tag in t['prompt'])]


def claude_prompt(body):
    """The prompt of a Messages request, as Claude's fixture finds it."""
    prompt = ''
    for message in body.get('messages', []):
        content = message.get('content')
        if message.get('role') != 'user':
            continue
        for part in ([{'type': 'text', 'text': content}] if isinstance(content, str) else content):
            if part.get('type') == 'text' and not part['text'].lstrip().startswith('<'):
                prompt = part['text']
    return prompt


def codex_prompt(body):
    """The prompt of a Responses request, as Codex's fixture finds it."""
    prompt = ''
    for item in body.get('input', []):
        if item.get('type') == 'message' and item.get('role') == 'user':
            text = ''.join(part.get('text', '') for part in item.get('content', []) if isinstance(part, dict))
            if not text.lstrip().startswith('<'):
                prompt = text
    return prompt


class ClaudeModel(cc.Model, Turns):
    """Claude's fixture model, with a say of its own for a prompt carrying a role."""

    def __init__(self):
        Turns.__init__(self)
        cc.Model.__init__(self)

    def respond(self, body):
        p = plan(claude_prompt(body)) if body.get('tools') else None
        if not p:
            return super().respond(body)
        self.note(p, claude_prompt(body))
        text = pieces(p.role) if p.gate else [p.text]
        return {'blocks': [{'type': 'text', 'text': text}], 'pause': p.gate, 'stop': None, 'status': None, 'hold': None, 'tokens': 10}


class CodexModel(cx.Model, Turns):
    """Codex's fixture model, with a say of its own for a prompt carrying a role. A gated answer is
    preceded by a whole one, so that a turn interrupted half-way leaves something the session said."""

    def __init__(self):
        Turns.__init__(self)
        cx.Model.__init__(self)

    def respond(self, body):
        p = plan(codex_prompt(body))
        if not p:
            return super().respond(body)
        self.note(p, codex_prompt(body))
        if p.gate:
            return 0, [self.message(f'{p.role} early answer.')], None, (pieces(p.role), p.gate)
        return 0, [self.message(p.text)], None, None


class ChatModel(ThreadingHTTPServer, Turns):
    """A loopback chat-completions model for OpenCode, scripted as the others are."""
    daemon_threads = True

    def __init__(self):
        Turns.__init__(self)
        ThreadingHTTPServer.__init__(self, ('127.0.0.1', 0), ChatHandler)
        self.gates, self.waiting = {}, set()
        self.url = f'http://127.0.0.1:{self.server_port}'
        threading.Thread(target=self.serve_forever, daemon=True).start()

    def gate(self, name):
        with self.mutex:
            return self.gates.setdefault(name, threading.Event())

    def wait(self, name):
        with self.mutex:
            self.waiting.add(name)
        assert self.gate(name).wait(120), f'gate {name} was never released'
        with self.mutex:
            self.waiting.discard(name)

    def held(self, name):
        with self.mutex:
            return name in self.waiting

    def release(self, name):
        self.gate(name).set()

    def close(self):
        for name in list(self.gates):
            self.release(name)
        self.shutdown()
        self.server_close()


class ChatHandler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get('Content-Length', '0'))))
        users = [m for m in body.get('messages', []) if m['role'] == 'user']
        last = users[-1]['content'] if users else ''
        prompt = last if isinstance(last, str) else ''.join(c.get('text', '') for c in last)
        p = plan(prompt)
        if p:
            self.server.note(p, prompt)
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.end_headers()
        try:
            self.stream(body, p)
        except (BrokenPipeError, ConnectionResetError):
            pass  # A held answer is cut off when its turn is interrupted.

    def stream(self, body, p):
        def chunk(delta=None, finish=None, **extra):
            data = dict({'id': 'chatcmpl-workflow', 'object': 'chat.completion.chunk', 'created': int(time.time()),
                         'model': body.get('model', 'fixture'),
                         'choices': [] if delta is None else [{'index': 0, 'delta': delta, 'finish_reason': finish}]}, **extra)
            self.wfile.write(('data: ' + json.dumps(data) + '\n\n').encode())
            self.wfile.flush()
        chunk({'role': 'assistant', 'content': ''})
        if p and p.gate:
            for n, piece in enumerate(pieces(p.role)):
                if n == PIECES // 2:
                    self.server.wait(p.gate)
                time.sleep(cc.PACE)
                chunk({'content': piece})
        else:
            chunk({'content': p.text if p else 'fixture answer'})
        chunk({}, 'stop')
        chunk(usage={'prompt_tokens': 12, 'completion_tokens': 3, 'total_tokens': 15})
        self.wfile.write(b'data: [DONE]\n\n')
        self.wfile.flush()


# ---- OpenCode's probe ----------------------------------------------------------------------------------

PROBE = r"""
import { appendFileSync, readFileSync } from 'node:fs'
export default { id: 'slorp.workflow-smoke', setup(ctx, options = ctx.options) {
  const timer = setInterval(() => {
    try {
      const { sessionId, opencodeURL } = JSON.parse(readFileSync(process.env.SLORP_MANAGED_FILE, 'utf8'))
      appendFileSync(options.out, JSON.stringify({ sessionId, url: opencodeURL, password: process.env.OPENCODE_PASSWORD ?? '', pid: process.pid }) + '\n')
      clearInterval(timer)
    } catch {}
  }, 200)
  return () => clearInterval(timer)
} }
"""


# ---- Slorp ---------------------------------------------------------------------------------------------

class Slorp:
    """A Slorp of this run's own, built from this checkout, reached over HTTP."""

    def __init__(self, root, env, port, need):
        binary = root/'slorp'
        subprocess.run(['go', 'build', '-o', str(binary), '.'], cwd=REPO, check=True)
        self.base = f'http://127.0.0.1:{port}'
        self.root = root
        self.log = open(root/'slorp.log', 'w')
        missing = str(root/'none')
        args = [str(binary), '-addr', f'127.0.0.1:{port}', '-data', str(root/'slorp-data'),
                '-claude', 'claude' if 'claude' in need else missing, '-plugin', str(PLUGIN),
                '-codex', shutil.which('codex') if 'codex' in need else '',
                '-opencode', shutil.which('opencode') if 'opencode' in need else missing,
                '-go', '', '-llm', '']
        self.proc = subprocess.Popen(args, cwd=root, env=dict(env, SLORP_URL=self.base), stdout=self.log, stderr=self.log,
                                     start_new_session=True)
        self.trees = lc.ProcessTrees()
        self.trees.add(self.proc)
        cc.wait_for(self.up, 60, 'Slorp to listen')

    def up(self):
        try:
            self.get('/api/sessions')
            return True
        except OSError:
            return False

    def request(self, method, path, body=None, seconds=60):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method, headers={'Content-Type': 'application/json'})
        try:
            with OPENER.open(req, timeout=seconds) as res:
                text = res.read().decode()
                return res.status, json.loads(text) if text else None
        except urllib.error.HTTPError as err:
            text = err.read().decode()
            try:
                return err.code, json.loads(text)
            except ValueError:
                return err.code, text

    def get(self, path):
        with OPENER.open(self.base + path, timeout=10) as res:
            return json.loads(res.read())

    def post(self, path, body=None):
        return self.request('POST', path, {} if body is None else body)

    def state(self):
        return self.get('/api/sessions')

    def sessions(self):
        return self.state()['sessions']

    def session(self, sid):
        return next((s for s in self.sessions() if s['id'] == sid), None)

    def until(self, sid, what, ok, seconds=WAIT):
        found = {}

        def probe():
            found['s'] = self.session(sid)
            return found['s'] is not None and ok(found['s'])
        try:
            cc.wait_for(probe, seconds, what)
        except AssertionError:
            raise AssertionError(f'{what}: {json.dumps(found.get("s"), indent=1)[:3000]}') from None
        return found['s']

    def close(self):
        self.proc.terminate()
        try:
            self.proc.wait(15)
        except subprocess.TimeoutExpired:
            os.killpg(self.proc.pid, signal.SIGKILL)
            self.proc.wait()
        for group in set(self.trees.remaining(self.proc).values()):
            try:
                os.killpg(group, signal.SIGKILL)
            except ProcessLookupError:
                pass
        try:
            cc.wait_for(lambda: not self.trees.remaining(self.proc), 10, 'what Slorp started to end')
        finally:
            self.trees.close()
            self.log.close()


class Watch(threading.Thread):
    """Reads one run over and over and keeps what it needs of how it went: every message each node was
    sent, each held thing, and every reading that differed from the one before."""

    def __init__(self, slorp, run):
        super().__init__(daemon=True)
        self.slorp, self.run_id = slorp, run
        self.messages, self.held, self.snaps = {}, {}, []
        self.done, self.last = threading.Event(), None
        self.start()

    def run(self):
        while not self.done.is_set():
            self.read()
            time.sleep(0.04)
        self.read()

    def read(self):
        try:
            status, run = self.slorp.request('GET', f'/api/runs/{self.run_id}', seconds=10)
        except OSError:
            return
        if status != 200 or run == self.last:
            return
        self.last = run
        self.snaps.append(run)
        for node, n in run['nodes'].items():
            message = n.get('message') or {}
            kept = self.messages.setdefault(node, [])
            if message.get('id') and (not kept or kept[-1] != (message['id'], message['text'])):
                if not kept or kept[-1][0] != message['id'] or kept[-1][1] != message['text']:
                    kept.append((message['id'], message['text']))
        for h in run['held']:
            self.held.setdefault(h['id'], h)

    def stop(self):
        self.done.set()
        self.join()
        return self


def expand(text, response=''):
    """What a handoff's text comes to, as the run renders it."""
    text = text.replace('{{response}}', response)
    text = text.replace('{{phrases.changes_required}}', CHANGES).replace('{{phrases.work_approved}}', APPROVED)
    return text.strip()


def review_text(mode=''):
    return (f'wf:review{" mode:" + mode if mode else ""}\nReview this implementation:\n\n{{{{response}}}}\n\n'
            'End with {{phrases.changes_required}} or {{phrases.work_approved}}, alone on the last line.')


FIX_TEXT = 'wf:impl\nFix what the reviewer found:\n\n{{response}}'
CLOSING_TEXT = 'Approved: {{response}}'


# ---- the world -----------------------------------------------------------------------------------------

class World:
    """What every scenario shares: one Slorp, the three models, and the knowledge each scenario adds to."""

    def __init__(self, root, env, slorp, models, work, need, probe):
        self.root, self.env, self.slorp, self.models, self.work, self.need = root, env, slorp, models, work, need
        self.probe = probe
        self.profiles, self.phrases, self.runs, self.watches = {}, {}, [], []
        self.attached, self.marks = [], {}

    def mark(self):
        """Begin counting what the models are asked from here, as each scenario does."""
        self.marks = {name: len(model.turns) for name, model in self.models.items()}

    def asked(self, harness, role=None, tag=None):
        """What a harness's model has been asked since the mark, of a role or holding a tag."""
        model = self.models[harness]
        with model.mutex:
            turns = model.turns[self.marks.get(harness, 0):]
        return [t['prompt'] for t in turns if (role is None or t['role'] == role) and (tag is None or tag in t['prompt'])]

    # Knowledge

    def make(self, path, body):
        status, out = self.slorp.post(path, body)
        assert status == 200 and out.get('id'), (path, body, status, out)
        return out

    def handoff(self, name, text):
        return self.make('/api/handoffs', {'name': name, 'text': text})['id']

    def workflow(self, name, nodes, edges, entry, ends=(), **more):
        """Save a workflow whose nodes are (id, harness, gather), ends (id, label, kind) and edges (id, from, to,
        handoff, when, limit, then), and return its id; it must check clean of errors."""
        body = dict({'name': name, 'entry': entry,
                     'nodes': [{'id': n, 'label': n, 'profile': self.profiles[h], 'gather': g, 'x': 40 + 220 * i, 'y': 40}
                               for i, (n, h, g) in enumerate(nodes)]
                     + [{'id': n, 'label': label, 'end': kind, 'x': 40 + 220 * i, 'y': 160} for i, (n, label, kind) in enumerate(ends)],
                     'edges': [{'id': i, 'from': f, 'to': t, 'handoff': h, 'when': self.phrases.get(w, ''), 'limit': limit, 'then': then}
                               for i, f, t, h, w, limit, then in edges]}, **more)
        out = self.make('/api/workflows', body)
        errors = [p for p in out['problems'] if p['level'] == 'error']
        assert not errors, errors
        return out['id']

    # Runs

    def begin(self, workflow, input, origin=None):
        """Begin a run from input or, with origin, from an open session as one of its nodes, {node, session, label}."""
        body = {'workflow': workflow, 'dir': str(self.work), 'effort': '', 'input': input, 'startRuntime': False}
        path = '/api/runs'
        if origin:
            body['from'], path = origin, '/api/runs/from'
        status, out = self.slorp.post(path, body)
        assert status == 202, (status, out)
        self.runs.append(out['id'])
        watch = Watch(self.slorp, out['id'])
        self.watches.append(watch)
        return out['id'], watch

    def get(self, run):
        status, out = self.slorp.request('GET', f'/api/runs/{run}')
        assert status == 200, (status, out)
        return out

    def wait_run(self, run, what, ok, seconds=WAIT):
        found = {}

        def probe():
            found['r'] = self.get(run)
            return ok(found['r'])
        try:
            cc.wait_for(probe, seconds * PATIENCE, what)
        except AssertionError:
            raise AssertionError(f'{what}: {json.dumps(found.get("r"), indent=1)[:6000]}') from None
        return found['r']

    def finished(self, run, seconds=WAIT * 2):
        return self.wait_run(run, 'the run to finish', lambda r: r['state'] == 'finished', seconds)

    def item(self, run):
        """The Attention item of a finished run, once it is there."""
        return cc.wait_for(lambda: next((i for i in self.slorp.state()['items'] if i['id'] == f'run-{run}'), None), 30,
                           'the run\'s item under Attention')

    def session(self, run, node):
        sid = self.get(run)['nodes'][node].get('session')
        assert sid, (run, node)
        s = self.slorp.session(sid)
        assert s is not None, (run, node, sid)
        return s

    def stop_sessions(self, run):
        """Stop the session of each node of a run that is still open, as the page's Stop does."""
        for n in self.get(run)['nodes'].values():
            if n.get('session') and self.slorp.session(n['session']):
                self.slorp.post(f'/api/sessions/{n["session"]}/stop')

    # Checks on how a node's turns ended

    def check_ends(self, run, watch, node):
        """Every turn of a node ended answered and alone, naming the message the run sent it: the first
        message by the id the run gave it, and each later one by the reply Slorp queued."""
        s = self.session(run, node)
        n = self.get(run)['nodes'][node]
        sent = watch.messages[node]
        ends = s.get('ends', [])
        assert n['entered'] == len(sent) == len(ends), (node, n['entered'], sent, ends)
        assert [e.get('replies', []) for e in ends] == [[m[0]] for m in sent], (node, sent, ends)
        assert all(e['outcome'] == 'answered' and not e.get('joined') for e in ends), (node, ends)
        assert sent[0][0] == first_id(run, node) and ends[0].get('replies') == [first_id(run, node)], (node, sent, ends)
        for rid, _ in sent[1:]:
            reply = next((r for r in s.get('replies', []) if r['id'] == rid), None)
            assert reply and reply['state'] == 'delivered', (node, rid, s.get('replies'))
        return s, ends

    # Interrupts, each harness's own way

    def half_shown(self, sid, role):
        """Wait for Slorp to show the half of a held answer as it is written."""
        return self.slorp.until(sid, f'half of {role} to be shown',
                                lambda s: [b['text'] for b in s.get('saying', [])] == [half(role)])

    def interrupt(self, harness, sid, role, gate):
        if harness == 'claude':
            job = self.slorp.until(sid, 'the job to be known', lambda s: s.get('job'))['job']
            term = cc.Terminal(['claude', 'attach', job], self.work, self.env)
            self.attached.append(term)
            term.wait(f'gate:{gate}', 30)
            term.type('\x1b')
        elif harness == 'opencode':
            info = cc.wait_for(lambda: next((r for r in self.probe_records() if r['sessionId'] == sid), None), 30,
                               'the probe to tell the runtime of the session')
            location = '?' + urllib.parse.urlencode({'location[directory]': str(self.work)})
            assert oc.native(info['url'], f'/api/session/{sid}/interrupt' + location, {}, password=info['password']) == {'interrupted': True}
        else:
            sock = Path(self.env['CODEX_HOME'])/'app-server-control/app-server-control.sock'
            peer = cx.Client(str(sock), 'workflow-smoke')
            try:
                resumed = peer.call('thread/resume', {'threadId': sid, 'excludeTurns': False})
                assert 'thread' in resumed, resumed
                turn = resumed['thread']['turns'][-1]
                assert turn['status'] == 'inProgress', turn
                assert peer.call('turn/interrupt', {'threadId': sid, 'turnId': turn['id']}) == {}
            finally:
                peer.close()

    def probe_records(self):
        if not self.probe.exists():
            return []
        return [json.loads(line) for line in self.probe.read_text().splitlines() if line.strip()]


# ---- scenarios -----------------------------------------------------------------------------------------

def single(w):
    """A one-node run on Claude Code."""
    flow = w.workflow('Single', [('solo', 'claude', False)], [], 'solo')
    run, watch = w.begin(flow, 'wf:solo Say hello.')
    r = w.finished(run)
    watch.stop()
    assert r['nodes']['solo']['entered'] == 1 and r['held'] == [] and r['delivered'] == 0, r
    assert w.asked('claude', 'solo') == ['wf:solo Say hello.'], w.asked('claude', 'solo')
    s, _ = w.check_ends(run, watch, 'solo')
    assert s['agent'] == 'claude' and s['kind'] == 'background', s
    passed('a one-node run on Claude Code starts its session, ends its one turn answered, and finishes; the run\'s first '
           f'message {first_id(run, 'solo')} is the one the session\'s first turn names')
    w.stop_sessions(run)


def loop_setup(w, name, mode, limits):
    """The implementer on Claude Code and the reviewer on OpenCode. Returns the workflow and its handoffs' texts."""
    h_rev = w.handoff(f'{name}: review', review_text(mode))
    h_fix = w.handoff(f'{name}: fix', FIX_TEXT)
    flow = w.workflow(name, [('impl', 'claude', False), ('rev', 'opencode', False)],
                      [('e_ir', 'impl', 'rev', h_rev, '', limits[0], 'ask'),
                       ('e_ri', 'rev', 'impl', h_fix, 'changes_required', limits[1], 'ask')], 'impl')
    return flow


def loop(w):
    """The loop, unattended to its end."""
    flow = loop_setup(w, 'Loop', '', (3, 2))
    run, watch = w.begin(flow, 'wf:impl Build the feature.')
    r = w.finished(run, 300)
    watch.stop()
    impl, rev = r['nodes']['impl'], r['nodes']['rev']
    assert (impl['entered'], rev['entered']) == (2, 2) and r['held'] == [] and r['state'] == 'finished', r
    assert r['sent'] == {'e_ir': 2, 'e_ri': 1} and r['delivered'] == 3, r
    assert impl['state'] == rev['state'] == 'resting' and not impl.get('stuck') and not rev.get('stuck'), r
    passed('the loop ran unattended to its end: the implementer on Claude Code was entered twice, the reviewer on OpenCode '
           'twice, the reviewer asked for changes once and approved the second time, and nothing is held')

    v1, v2 = 'Implementation v1 done.', 'Implementation v2 done.'
    found = f'Findings for v1: handle the error case.\n\n{CHANGES}'
    texts = {'impl': ['wf:impl Build the feature.', expand(FIX_TEXT, found)],
             'rev': [expand(review_text(), v1), expand(review_text(), v2)]}
    assert [t for _, t in watch.messages['impl']] == texts['impl'], watch.messages['impl']
    assert [t for _, t in watch.messages['rev']] == texts['rev'], watch.messages['rev']
    assert w.asked('claude', 'impl') == texts['impl'], w.asked('claude', 'impl')
    assert w.asked('opencode', 'review') == texts['rev'], w.asked('opencode', 'review')
    assert all(CHANGES in t and APPROVED in t for t in texts['rev']) and found in texts['impl'][1]
    passed('each handoff arrived as rendered: the reviewer was sent the implementer\'s actual answer with both phrases\' '
           'texts, and the implementer the reviewer\'s findings')

    for node in ('impl', 'rev'):
        w.check_ends(run, watch, node)
    passed('each node\'s turns left ends naming the run\'s messages: four turns, each answered, none joined, each naming '
           'the one message the run sent it (the second by the reply Slorp queued, delivered)')
    for node, harness in (('impl', 'Claude Code'), ('rev', 'OpenCode')):
        passed(f'{harness}: the first message of the {node} session, {first_id(run, node)}, is named by that session\'s first turn '
               '(Launch.Message, on a real session)')
    w.stop_sessions(run)
    return run


def limit(w):
    """The loop holds at its limit."""
    flow = loop_setup(w, 'Limit', 'strict', (3, 2))
    run, watch = w.begin(flow, 'wf:impl Build the feature.')
    r = w.wait_run(run, 'the loop to hold at its limit', lambda r: r['held'], 300)
    held, = r['held']
    assert r['state'] == 'running' and held['kind'] == 'limit' and held['edge'] == 'e_ri' and held['node'] == 'rev', r
    assert r['sent'] == {'e_ir': 3, 'e_ri': 2} and r['nodes']['impl']['entered'] == 3 and r['nodes']['rev']['entered'] == 3, r
    assert 'Findings for v3' in held['text'] and held['text'] == expand(FIX_TEXT, f'Findings for v3: handle the error case.\n\n{CHANGES}'), held
    time.sleep(3)
    assert w.get(run)['held'] == [held] and len(w.asked('claude', 'impl')) == 3, w.get(run)
    passed('the reviewer never approves: after two automatic sends the run holds reviewer-to-implementer as `limit`, '
           'with its text as rendered, the run still `running`, and nothing more is sent')

    status, out = w.slorp.post(f'/api/runs/{run}/held/{held["id"]}', {'do': 'send', 'text': held['text']})
    assert status == 204, (status, out)
    r = w.wait_run(run, 'the next hold', lambda r: r['held'] and r['held'][0]['id'] != held['id'])
    next_held, = r['held']
    assert r['state'] == 'running' and next_held['kind'] == 'limit' and next_held['edge'] == 'e_ir' and next_held['node'] == 'impl', r
    assert r['nodes']['impl']['entered'] == 4 and w.asked('claude', 'impl')[3] == held['text'], r
    assert 'Implementation v4 done.' in next_held['text'], next_held
    assert r['sent'] == {'e_ir': 3, 'e_ri': 2} and r['delivered'] == 6, r
    passed('sending the held handoff through the API delivers it, unchanged, and the implementer\'s next answer holds '
           'implementer-to-reviewer at its limit in turn')

    status, out = w.slorp.post(f'/api/runs/{run}/held/{next_held["id"]}', {'do': 'drop'})
    assert status == 204, (status, out)
    r = w.finished(run, 30)
    watch.stop()
    assert r['held'] == [] and r['nodes']['rev']['entered'] == 3, r
    passed('dropping the next held handoff finishes the run')
    w.stop_sessions(run)


def phrase(w):
    """A response that ends with no phrase."""
    flow = loop_setup(w, 'Phrase', 'silent', (1, 1))
    run, watch = w.begin(flow, 'wf:impl Build the feature.')
    r = w.wait_run(run, 'the reply with no phrase to be held', lambda r: r['held'], 300)
    held, = r['held']
    asked = [p['id'] for p in w.slorp.state()['knowledge']['phrases']]
    assert held['kind'] == 'phrase' and held['node'] == 'rev' and r['state'] == 'running', r
    assert sorted(held['turn']['asked']) == sorted(asked) and 'I have no verdict' in held['turn']['response'], held
    assert r['sent'] == {'e_ir': 1} and r['nodes']['impl']['entered'] == 1 and r['nodes']['rev']['state'] == 'resting', r
    time.sleep(3)
    assert w.get(run)['held'] == [held] and w.get(run)['nodes']['impl']['entered'] == 1
    passed('a reviewer\'s response that ends with none of the phrases it was asked for holds as `phrase`, with both phrases '
           'asked, and nothing goes on')

    changes = w.phrases['changes_required']
    status, out = w.slorp.post(f'/api/runs/{run}/held/{held["id"]}', {'do': 'phrase', 'phrase': changes})
    assert status == 204, (status, out)
    r = w.wait_run(run, 'the run to go on', lambda r: r['nodes']['impl']['entered'] == 2 and r['held'] and r['held'][0]['kind'] == 'limit')
    assert r['sent'] == {'e_ir': 1, 'e_ri': 1} and r['held'][0]['edge'] == 'e_ir', r
    passed('answering it with a phrase moves the run on: the reviewer\'s response is taken as ending with '
           f'{CHANGES!r}, its edge goes, and the implementer is entered again')
    status, out = w.slorp.post(f'/api/runs/{run}/held/{r["held"][0]["id"]}', {'do': 'drop'})
    assert status == 204, (status, out)
    w.finished(run, 30)
    watch.stop()
    w.stop_sessions(run)


def deep(w):
    """The deep review with a separate aggregator, with a Codex node."""
    models = w.models
    gate = 'deep'
    h_c = w.handoff('Deep: to Claude reviewer', f'wf:rev-claude gate:{gate}\nReview the plan:\n\n{{{{response}}}}')
    h_o = w.handoff('Deep: to OpenCode reviewer', 'wf:rev-opencode\nReview the plan:\n\n{{response}}')
    h_x = w.handoff('Deep: to Codex reviewer', 'wf:rev-codex\nReview the plan:\n\n{{response}}')
    h_a = w.handoff('Deep: to the aggregator', 'wf:agg {{response}}')
    flow = w.workflow('Deep', [('split', 'claude', False), ('rev_c', 'claude', False), ('rev_o', 'opencode', False),
                               ('rev_x', 'codex', False), ('agg', 'opencode', True)],
                      [('s_c', 'split', 'rev_c', h_c, '', 1, 'ask'), ('s_o', 'split', 'rev_o', h_o, '', 1, 'ask'),
                       ('s_x', 'split', 'rev_x', h_x, '', 1, 'ask'), ('c_a', 'rev_c', 'agg', h_a, '', 1, 'ask'),
                       ('o_a', 'rev_o', 'agg', h_a, '', 1, 'ask'), ('x_a', 'rev_x', 'agg', h_a, '', 1, 'ask')], 'split')
    run, watch = w.begin(flow, 'wf:split Plan the change.')
    # The reviewer whose edge comes first is held, and the others end ahead of it.
    cc.wait_for(lambda: models['claude'].held(gate), WAIT * 2, 'the Claude reviewer to be held half-way')
    r = w.wait_run(run, 'the other two reviewers to rest', lambda r: r['nodes']['rev_o']['state'] == 'resting'
                   and r['nodes']['rev_x']['state'] == 'resting', 300)
    time.sleep(4)
    r = w.get(run)
    assert r['state'] == 'running' and r['nodes']['rev_c']['state'] == 'working' and r['held'] == [], r
    agg = r['nodes']['agg']
    assert agg['state'] == 'fresh' and not agg.get('session') and len(agg.get('waiting') or []) == 2 and agg['entered'] == 0, agg
    assert w.asked('opencode', 'agg') == [], w.asked('opencode', 'agg')
    passed('with the Claude reviewer held half-way and the OpenCode and Codex reviewers done, the aggregator is `fresh`, '
           'has no session, holds the two arrivals, and its model has had no request')

    models['claude'].release(gate)
    r = w.finished(run, 300)
    watch.stop()
    first = next(s for s in watch.snaps if s['nodes']['agg']['state'] != 'fresh')
    assert all(first['nodes'][n]['state'] == 'resting' for n in ('rev_c', 'rev_o', 'rev_x')), first['nodes']
    reviews = [whole('rev-claude'), 'Answer from rev-opencode.', 'Answer from rev-codex.']
    message = '\n\n'.join(f'wf:agg {t}' for t in reviews)
    assert r['nodes']['agg']['entered'] == 1 and [t for _, t in watch.messages['agg']] == [message], watch.messages['agg']
    assert w.asked('opencode', 'agg') == [message], w.asked('opencode', 'agg')
    assert len(watch.messages['agg']) == 1 and watch.messages['agg'][0][0] == first_id(run, 'agg')
    passed('the aggregator\'s session was started once and delivered to once, after all three reviewers had rested, and its '
           'one message holds the three reviews in the order of the workflow\'s edges (the held Claude reviewer\'s first, '
           'though it arrived last), joined by a blank line')
    assert r['held'] == [] and r['state'] == 'finished' and r['sent'] == {k: 1 for k in ('s_c', 's_o', 's_x', 'c_a', 'o_a', 'x_a')}, r
    for node in ('split', 'rev_c', 'rev_o', 'rev_x', 'agg'):
        w.check_ends(run, watch, node)
    passed('every node\'s one turn ended answered naming the run\'s first message, the Codex reviewer\'s included '
           f'({first_id(run, 'rev_x')}: the first message of a Codex session, as its client message id), and the run finished')
    w.stop_sessions(run)


def end_setup(w, name, mode, limits, then='ask', back=True, closing=True):
    """The loop with ends: a success end, "Approved", on the approval phrase, through a closing handoff when
    `closing`, and a failure end, "Failed", on a phrase no reviewer says. Without `back` the reviewer has no
    edge on the changes phrase. Returns the workflow."""
    if 'broken' not in w.phrases:
        w.phrases['broken'] = w.make('/api/phrases', {'name': 'broken', 'text': 'WORK BROKEN'})['id']
    h_rev = w.handoff(f'{name}: review', review_text(mode))
    h_fix = w.handoff(f'{name}: fix', FIX_TEXT)
    h_done = w.handoff(f'{name}: approved', CLOSING_TEXT) if closing else ''
    edges = [('e_ir', 'impl', 'rev', h_rev, '', limits[0], 'ask')]
    if back:
        edges.append(('e_ri', 'rev', 'impl', h_fix, 'changes_required', limits[1], then))
    edges += [('e_ra', 'rev', 'approved', h_done, 'work_approved', 1, 'ask'), ('e_rf', 'rev', 'failed', '', 'broken', 1, 'ask')]
    return w.workflow(name, [('impl', 'claude', False), ('rev', 'opencode', False)], edges, 'impl',
                      ends=[('approved', 'Approved', 'success'), ('failed', 'Failed', 'failure')])


def end(w):
    """The loop that reaches its success end."""
    flow = end_setup(w, 'End', '', (3, 2))
    run, watch = w.begin(flow, 'wf:impl Build the feature.')
    r = w.finished(run, 300)
    watch.stop()
    final = f'Findings for v2: all of it is handled.\n\n{APPROVED}'
    result = expand(CLOSING_TEXT, final)
    reached, = r['reached']
    assert r['outcome'] == 'success' and r['end'] == 'approved' and r['state'] == 'finished' and r['held'] == [] and not r.get('lost'), r
    assert (reached['end'], reached['node'], reached['edge']) == ('approved', 'rev', 'e_ra') and reached['text'] == result, reached
    assert result.startswith('Approved: Findings for v2') and result.endswith(APPROVED), result
    passed(f'the loop finished `success` at the end Approved, reached once from the reviewer on edge e_ra, its text the closing '
           f'handoff filled in with the reviewer\'s whole last response ({result!r})')

    assert r['sent'] == {'e_ir': 2, 'e_ri': 1} and r['delivered'] == 3 and (r['nodes']['impl']['entered'], r['nodes']['rev']['entered']) == (2, 2), r
    asked = (len(w.asked('claude')), len(w.asked('opencode')))
    time.sleep(3)
    assert asked == (2, 2) == (len(w.asked('claude')), len(w.asked('opencode'))), (asked, w.asked('claude'), w.asked('opencode'))
    passed('reaching the end counted toward neither `sent` nor `delivered`, which hold only the three handoffs between the two '
           'sessions, and no model was asked anything after the approval')

    copy = next(x for x in w.slorp.state()['runs'] if x['id'] == run)
    assert copy['outcome'] == 'success' and [(x['end'], x['node'], x['edge']) for x in copy['reached']] == [('approved', 'rev', 'e_ra')], copy
    assert not copy['reached'][0].get('text'), copy
    item = w.item(run)
    assert item['ask'] == 'The run ended at "Approved".' and item['urgency'] == 'whenever', item
    passed('the run in /api/sessions has the reached end without its text, and the finished run\'s item says '
           'The run ended at "Approved". whenever the user likes')
    w.stop_sessions(run)


def end_incomplete(w):
    """The loop that stops at its limit before it reaches an end."""
    flow = end_setup(w, 'End incomplete', 'strict', (3, 1), then='stop', closing=False)
    run, watch = w.begin(flow, 'wf:impl Build the feature.')
    r = w.finished(run, 300)
    watch.stop()
    assert r['outcome'] == 'incomplete' and not r.get('end') and not r.get('reached') and r['held'] == [], r
    assert [(x['kind'], x['node'], x['edge']) for x in r['lost']] == [('limit', 'rev', 'e_ri')], r
    assert r['sent'] == {'e_ir': 2, 'e_ri': 1} and r['delivered'] == 3 and r['nodes']['rev']['entered'] == 2, r
    passed('a reviewer that never approves, its edge back stopping after one send: the run finished `incomplete`, with no end, '
           'nothing reached, and the edge from the reviewer to the implementer lost as `limit`')

    item = w.item(run)
    assert item['ask'] == 'The run ended without reaching an end.' and item['urgency'] == 'awaiting', item
    passed('the finished run\'s item says The run ended without reaching an end., awaiting the user')
    w.stop_sessions(run)


def nowhere(w):
    """A response that goes along no edge, in a workflow that has an end."""
    flow = end_setup(w, 'Nowhere', '', (1, 1), back=False, closing=False)
    run, watch = w.begin(flow, 'wf:impl Build the feature.')
    r = w.wait_run(run, 'the response to be held', lambda r: r['held'], 300)
    held, = r['held']
    response = f'Findings for v1: handle the error case.\n\n{CHANGES}'
    assert r['state'] == 'running' and held['kind'] == 'nowhere' and held['node'] == 'rev' and held['turn']['response'] == response, r
    assert r['sent'] == {'e_ir': 1} and not r.get('outcome') and not r.get('reached'), r
    ask = next(i for i in w.slorp.state()['items'] if i['id'] == f'run-{run}-{held["id"]}')
    assert ask['ask'] == 'rev\'s response has nowhere to go. Say where to send it.' and ask['urgency'] == 'awaiting', ask
    passed('a reviewer whose response ends with a phrase no edge out of it waits on is held as `nowhere`, with the run still '
           '`running` and an item under Attention asking where it goes')

    status, out = w.slorp.post(f'/api/runs/{run}/held/{held["id"]}', {'do': 'send', 'text': response})
    assert status == 400, (status, out)
    assert w.get(run)['held'] == [held] and w.get(run)['state'] == 'running'
    passed('sending a response that has nowhere to go is refused with a 400, and it is still held')

    status, out = w.slorp.post(f'/api/runs/{run}/held/{held["id"]}', {'do': 'route', 'end': 'failed'})
    assert status == 204, (status, out)
    r = w.finished(run, 30)
    watch.stop()
    reached, = r['reached']
    assert r['outcome'] == 'failure' and r['end'] == 'failed' and r['held'] == [] and not r.get('lost'), r
    assert reached['end'] == 'failed' and reached['node'] == 'rev' and not reached.get('edge') and reached['text'] == response, reached
    assert r['sent'] == {'e_ir': 1} and r['delivered'] == 1, r
    item = w.item(run)
    assert item['ask'] == 'The run ended at "Failed".' and item['urgency'] == 'awaiting', item
    passed('routing it to the failure end finished the run `failure` there, the response as written and no edge, and the '
           'finished run\'s item says The run ended at "Failed"., awaiting the user')
    w.stop_sessions(run)


def interrupted(harness):
    """A turn interrupted the harness's own way is not handed on."""
    sink = 'claude'
    names = {'claude': 'Claude Code', 'opencode': 'OpenCode', 'codex': 'Codex'}
    how = {'claude': 'Esc in an attached terminal', 'opencode': 'OpenCode\'s interrupt', 'codex': 'turn/interrupt'}

    def scenario(w):
        role, gate, down = f'int-{harness}', f'int_{harness}', f'sink-{harness}'
        h = w.handoff(f'Interrupt {harness}: hand on', f'wf:{down}\nHanded on:\n\n{{{{response}}}}')
        flow = w.workflow(f'Interrupt {harness}', [('x', harness, False), ('y', sink, False)],
                          [('e_xy', 'x', 'y', h, '', 1, 'ask')], 'x')
        model = w.models[harness]
        run, watch = w.begin(flow, f'wf:{role} gate:{gate} Work on this.')
        cc.wait_for(lambda: model.held(gate), WAIT, f'the {harness} model to be held half-way')
        sid = cc.wait_for(lambda: w.get(run)['nodes']['x'].get('session'), 30, 'the node\'s session')
        w.half_shown(sid, role)
        w.interrupt(harness, sid, role, gate)
        r = w.wait_run(run, 'the node to be stuck as interrupted', lambda r: r['nodes']['x'].get('stuck') == 'interrupted', 60)
        model.release(gate)
        time.sleep(4)
        r = w.get(run)
        x, y = r['nodes']['x'], r['nodes']['y']
        assert r['state'] == 'running' and x['state'] == 'working' and x['latest'] and r['held'] == [] and r['sent'] == {}, r
        assert y['state'] == 'fresh' and not y.get('session') and y['entered'] == 0 and not y.get('waiting'), y
        assert w.asked(sink, tag=down) == [], w.asked(sink, tag=down)
        s = w.slorp.session(sid)
        assert s['ends'][-1]['outcome'] == 'interrupted' and s['ends'][-1]['replies'] == [first_id(run, 'x')], s['ends']
        passed(f'{names[harness]}: a turn interrupted by {how[harness]} while the model was held half-way leaves its node stuck '
               f'as `interrupted`, its end filed `interrupted` naming the run\'s message, nothing handed on, and the '
               f'downstream {names[sink]} node fresh with no request to its model')

        last = s['lastReply']
        assert last, s
        expected = expand(f'wf:{down}\nHanded on:\n\n{{{{response}}}}', last)
        status, out = w.slorp.post(f'/api/runs/{run}/nodes/x/latest')
        assert status == 204, (status, out)
        r = w.finished(run, 180)
        watch.stop()
        assert w.asked(sink, tag=down) == [expected] and [t for _, t in watch.messages['y']] == [expected], (w.asked(sink, tag=down), expected)
        assert r['sent'] == {'e_xy': 1} and r['nodes']['y']['entered'] == 1 and r['held'] == [], r
        passed(f'Use Latest Response moves the run on with the text the {names[harness]} session last said ({last!r}): the '
               f'downstream node was sent exactly that, rendered, and the run finished')
        w.stop_sessions(run)
    scenario.__doc__ = f'An interrupted {names[harness]} turn.'
    return scenario


def begun(w):
    """The loop begun from a session started by hand, as its implementer."""
    claude = w.models['claude']
    known = {s['id'] for s in w.slorp.sessions()}
    status, out = w.slorp.post('/api/sessions', {'agent': 'claude', 'dir': str(w.work), 'model': 'haiku', 'name': 'By hand',
                                                 'prompt': 'wf:impl Build the feature.'})
    assert status == 202, (status, out)
    sid = out.get('sessionId') or cc.wait_for(lambda: [s['id'] for s in w.slorp.sessions() if s['id'] not in known and s['agent'] == 'claude'],
                                              60, 'the session started by hand to be listed')[0]
    v1 = 'Implementation v1 done.'
    s = w.slorp.until(sid, 'the first answer, its end told', lambda s: s['lastReply'] == v1 and len(s.get('ends', [])) == 1
                      and s.get('canReply'), WAIT * 2)
    assert s['agent'] == 'claude' and s['kind'] == 'background' and s['ends'][0]['outcome'] == 'answered', s
    flow = loop_setup(w, 'Begun', '', (3, 2))

    busy = 'wf:impl gate:busy Keep going.'
    status, reply = w.slorp.post(f'/api/sessions/{sid}/reply', {'text': busy})
    assert status == 202, (status, reply)
    cc.wait_for(lambda: claude.held('busy'), WAIT, 'the second turn by hand to be held half-way')
    w.slorp.until(sid, 'Slorp to hear that the second turn began', lambda s: s['lastPrompt'] == busy)
    origin = {'node': 'impl', 'session': sid, 'label': 'impl'}
    status, out = w.slorp.post('/api/runs/from', {'workflow': flow, 'dir': str(w.work), 'from': origin})
    assert (status, out) == (400, ['The session is at work.']), (status, out)
    passed('a run is not begun from a Claude Code session started by hand while a turn typed into it by hand is under way: '
           'The session is at work.')

    claude.release('busy')
    s = w.slorp.until(sid, 'the second answer, its end told', lambda s: len(s.get('ends', [])) == 2 and s['lastReply'] == whole('impl'))
    assert s['ends'][-1]['outcome'] == 'answered' and s['ends'][-1]['replies'] == [reply['id']], s['ends']
    # Claude Code's roster reads a session in the background `working` between its turns (WORKFLOWS-PLAN §8, U1).
    s = w.slorp.until(sid, 'the session to read working between its turns', lambda s: s['status'] == 'working', 60)
    w.mark()
    run, watch = w.begin(flow, '', origin)
    r = w.finished(run, 300)
    watch.stop()
    impl, rev = r['nodes']['impl'], r['nodes']['rev']
    assert impl.get('bound') and impl['session'] == sid and impl['state'] == 'resting' and not rev.get('bound'), r
    assert impl['entered'] == 2 and rev['entered'] == 3 and r['held'] == [] and not r['input'], r
    assert r['sent'] == {'e_ir': 3, 'e_ri': 2} and r['delivered'] == 5, r
    passed(f'the loop begun from that session as its implementer, once its turn had ended (the session reading {s["status"]!r}), '
           'ran to its end: the implementer node bound to the session and resting, entered only by the two fixes, the reviewer '
           'entered three times, and nothing held')

    found = [f'Findings for v{n}: handle the error case.\n\n{CHANGES}' for n in (0, 1)]
    texts = {'impl': [expand(FIX_TEXT, f) for f in found],
             'rev': [expand(review_text(), whole('impl')), expand(review_text(), v1), expand(review_text(), 'Implementation v2 done.')]}
    assert [t for _, t in watch.messages['impl']] == texts['impl'], watch.messages['impl']
    assert [t for _, t in watch.messages['rev']] == texts['rev'], watch.messages['rev']
    assert w.asked('claude', 'impl') == texts['impl'], w.asked('claude', 'impl')
    assert w.asked('opencode', 'review') == texts['rev'], w.asked('opencode', 'review')
    claudes = [x['id'] for x in w.slorp.sessions() if x['agent'] == 'claude' and x['id'] not in known]
    assert claudes == [sid], claudes
    passed('the session\'s latest response went to the reviewer as its first handoff, rendered, the entry was sent nothing, '
           'and each of the reviewer\'s findings came back to that same session as a reply; no other Claude Code session was started')

    s = w.slorp.session(sid)
    ends = s['ends'][-2:]
    assert [e.get('replies') for e in ends] == [[m[0]] for m in watch.messages['impl']], (ends, watch.messages['impl'])
    assert all(e['outcome'] == 'answered' and not e.get('joined') for e in ends), ends
    for rid, _ in watch.messages['impl']:
        queued = next((x for x in s.get('replies', []) if x['id'] == rid), None)
        assert queued and queued['state'] == 'delivered', (rid, s.get('replies'))
    copy = next(x for x in w.slorp.state()['runs'] if x['id'] == run)
    assert copy['nodes']['impl'].get('bound') and not copy['nodes']['rev'].get('bound'), copy['nodes']
    passed('each turn the run began in the bound session ended answered, naming the reply Slorp queued, delivered; and the run '
           'in /api/sessions says the node is bound')
    w.stop_sessions(run)


def stopped(w):
    """A run stopped while a node is working."""
    opencode = w.models['opencode']
    gate = 'stopme'
    h_ab = w.handoff('Stop: on', f'wf:stop-b gate:{gate}\nTake it:\n\n{{{{response}}}}')
    h_ba = w.handoff('Stop: back', 'wf:stop-a\nBack to you:\n\n{{response}}')
    flow = w.workflow('Stop', [('a', 'claude', False), ('b', 'opencode', False)],
                      [('e_ab', 'a', 'b', h_ab, '', 2, 'ask'), ('e_ba', 'b', 'a', h_ba, '', 2, 'ask')], 'a')
    run, watch = w.begin(flow, 'wf:stop-a Start it.')
    cc.wait_for(lambda: opencode.held(gate), WAIT * 2, 'the OpenCode node to be held half-way')
    r = w.get(run)
    a, b = r['nodes']['a'], r['nodes']['b']
    assert a['state'] == 'resting' and b['state'] == 'working' and r['state'] == 'running', r
    asid, bsid = a['session'], b['session']
    w.half_shown(bsid, 'stop-b')
    before = {'a': len(w.asked('claude', 'stop-a')), 'replies': len(w.slorp.session(asid).get('replies', [])), 'ends': w.slorp.session(asid)['ends']}
    status, out = w.slorp.post(f'/api/runs/{run}/stop')
    assert status == 204, (status, out)
    r = w.get(run)
    assert r['state'] == 'stopped' and r['held'] == [], r
    cc.wait_for(lambda: w.slorp.session(bsid) is None, 60, 'the working node\'s session to be stopped')
    opencode.release(gate)
    time.sleep(6)
    watch.stop()
    after = w.get(run)
    assert after['state'] == 'stopped' and after['held'] == [] and after['delivered'] == r['delivered'] == 1, after
    assert after['nodes']['a']['entered'] == 1 and after['nodes']['a']['state'] == 'resting', after
    assert len(w.asked('claude', 'stop-a')) == before['a'] == 1, w.asked('claude', 'stop-a')
    assert w.slorp.session(bsid) is None
    s = w.slorp.session(asid)
    assert s is not None and len(s.get('replies', [])) == before['replies'] and s['ends'] == before['ends'], s
    passed('a run stopped while a node was working delivers nothing afterwards: the working OpenCode session was stopped '
           'and left Slorp\'s sessions, its model\'s release moved nothing, and the resting Claude Code node got no reply and '
           'no request')
    assert s['status'] != 'done' and s['canReply'], s
    passed('the resting node\'s session was left open')
    w.stop_sessions(run)


SCENARIOS = {
    'single': (single, {'claude'}),
    'loop': (loop, {'claude', 'opencode'}),
    'limit': (limit, {'claude', 'opencode'}),
    'phrase': (phrase, {'claude', 'opencode'}),
    'deep': (deep, {'claude', 'opencode', 'codex'}),
    'end': (end, {'claude', 'opencode'}),
    'end-incomplete': (end_incomplete, {'claude', 'opencode'}),
    'nowhere': (nowhere, {'claude', 'opencode'}),
    'interrupt-claude': (interrupted('claude'), {'claude'}),
    'interrupt-opencode': (interrupted('opencode'), {'opencode', 'claude'}),
    'interrupt-codex': (interrupted('codex'), {'codex', 'claude'}),
    'stop': (stopped, {'claude', 'opencode'}),
    'begun': (begun, {'claude', 'opencode'}),
}


# ---- the run -------------------------------------------------------------------------------------------

def own_processes(home):
    """The processes whose environment names this run's home, which only what this run started has."""
    listing = subprocess.run(['ps', 'eww', '-axo', 'pid=,command='], capture_output=True, text=True).stdout
    mine = re.compile(r'(^| )HOME=' + re.escape(str(home)) + r'( |$)')
    found = {}
    for line in listing.splitlines():
        parts = line.split(None, 1)
        if len(parts) == 2 and int(parts[0]) != os.getpid() and mine.search(parts[1]):
            found[int(parts[0])] = parts[1].split(' ', 1)[0][:80]
    return found


def claude_daemon_dirs():
    """What Claude Code keeps of its daemons in /tmp, one directory for each home."""
    where = Path('/tmp')/f'cc-daemon-{os.getuid()}'
    return {d.name for d in where.iterdir()} if where.is_dir() else set()


def free_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def environment(root, claude_url):
    """One environment for everything this smoke starts: a home of its own for all three agents, and nothing of
    the real one but the search path."""
    env = cx.environment(root)
    env.update(oc.environment(root))
    env.update(ANTHROPIC_BASE_URL=claude_url, ANTHROPIC_API_KEY=cc.KEY, DISABLE_AUTOUPDATER='1',
               CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1')
    (Path(env['HOME'])/'.claude').mkdir(parents=True, exist_ok=True)
    return env


def diagnose(w, slorp, models, root):
    print('=== FAILED: diagnostics ===', flush=True)
    if w:
        for run in w.runs[-2:]:
            try:
                print(f'--- run {run} ---\n' + json.dumps(w.get(run), indent=1)[:12000], flush=True)
                for node, n in w.get(run)['nodes'].items():
                    if n.get('session'):
                        print(f'--- session of {node} ---\n' + json.dumps(slorp.session(n['session']), indent=1)[:4000], flush=True)
                        info = next((r for r in w.probe_records() if r['sessionId'] == n['session']), None)
                        if info:
                            kept = oc.native(info['url'], f'/api/session/{n["session"]}/message?limit=100&order=asc', None,
                                             password=info['password'], unwrap=False)
                            print(f'--- OpenCode\'s own transcript of {node}: its messages, their metadata and text ---', flush=True)
                            for m in kept['data']:
                                print('  ', m['type'], m['id'], json.dumps(m.get('metadata')), json.dumps(m.get('text', m.get('outcome')))[:100], flush=True)
            except Exception as error:
                print('(run unavailable:', error, ')', flush=True)
    for name, model in models.items():
        print(f'--- what the {name} model was asked ---', flush=True)
        for t in model.turns:
            print('  ', t['role'], t['gate'], repr(t['prompt'][:160]), flush=True)
    if slorp:
        slorp.log.flush()
        print('--- Slorp log (last 40 lines) ---\n' + '\n'.join((root/'slorp.log').read_text().splitlines()[-40:]), flush=True)
    print(f'--- the temporary directory is {root}; rerun with SLORP_SMOKE_KEEP=1 to keep it ---', flush=True)


def run(only, homes):
    names = only or list(SCENARIOS)
    need = set().union(*(SCENARIOS[n][1] for n in names))
    started = time.time()
    codex = shutil.which('codex')
    executable = shutil.which('opencode')
    assert shutil.which('claude') and executable and codex, 'Claude Code, OpenCode and Codex must be installed'
    with cx.workspace() as root:
        models, w, slorp = {}, None, None
        env = None
        try:
            if 'claude' in need:
                models['claude'] = ClaudeModel()
            if 'opencode' in need:
                models['opencode'] = ChatModel()
            if 'codex' in need:
                models['codex'] = CodexModel()
            env = environment(root, models['claude'].url if 'claude' in models else 'http://127.0.0.1:9')
            assert Path(env['HOME']) == root/'home' and Path(env['CODEX_HOME']).parent == root/'home', env
            homes.append(env['HOME'])
            work = root/'work'
            work.mkdir()
            subprocess.run(['git', 'init', '--quiet', str(work)], env=env, cwd=root, check=True)
            probe = root/'probe.jsonl'
            if 'opencode' in need:
                version = oc.version(executable, root, env)
                package = root/'probe'
                package.mkdir()
                (package/'package.json').write_text(json.dumps({'name': 'slorp-workflow-smoke', 'type': 'module', 'main': 'index.js'}))
                (package/'index.js').write_text(PROBE)
                config = oc.model_config(models['opencode'].url)
                config['permissions'] = [{'action': '*', 'resource': '*', 'effect': 'allow'}]
                config['plugins'] = [{'package': str(package), 'options': {'out': str(probe)}}]
                (root/'config/opencode/opencode.json').write_text(json.dumps(config))
            if 'codex' in need:
                cx.version(codex, env)
                cx.configure(env, models['codex'])
                control = Path(env['CODEX_HOME'])/'app-server-control/app-server-control.sock'
                terminal = cx.Terminal([codex], work, env)  # the daemon's owner, closed with the others
                cc.wait_for(control.exists, 60, 'the terminal to start its daemon')
                assert cx.own_endpoint(root), 'the daemon socket is not this run\'s'
                terminal.wait('Ask Codex to do anything', seconds=60)
            port = free_port()
            assert port != 4747
            if 'claude' in need:
                version = cc.claude(env, '--version').stdout.strip()
                assert version.startswith(cc.VERSION + ' '), f'this smoke is for Claude Code {cc.VERSION}, not {version}'
                cc.configure(env, f'http://127.0.0.1:{port}', work)
                assert json.loads((Path(env['HOME'])/'.claude/settings.json').read_text())['env']['SLORP_URL'] == f'http://127.0.0.1:{port}'
                assert cc.claude(env, 'agents', '--json', '--all').stdout.strip() == '[]', 'the home is not this run\'s own'
            slorp = Slorp(root, env, port, need)

            def ready():
                plugins = slorp.state().get('plugins', {})
                ok = True
                if 'claude' in need:
                    version = plugins.get('claude', {}).get('version', '')
                    ok = ok and plugins.get('claude', {}).get('installed') and tuple(map(int, version.split('.'))) >= (0, 1, 8)
                if 'opencode' in need:
                    ok = ok and bool(plugins.get('opencode'))
                if 'codex' in need:
                    ok = ok and plugins.get('codex', {}).get('running')
                return ok
            cc.wait_for(ready, 90, 'Slorp to have the agents ready')
            w = World(root, env, slorp, models, work, need, probe)
            for key, body in (('claude', {'name': 'Smoke Claude Code', 'engine': 'claude', 'model': 'haiku'}),
                              ('opencode', {'name': 'Smoke OpenCode', 'engine': 'opencode', 'opencodeModel': 'mock/fixture'}),
                              ('codex', {'name': 'Smoke Codex', 'engine': 'codex'})):
                if key in need:
                    w.profiles[key] = w.make('/api/profiles', body)['id']
            for name, text in (('changes_required', CHANGES), ('work_approved', APPROVED)):
                w.phrases[name] = w.make('/api/phrases', {'name': name, 'text': text})['id']
            for name in names:
                began = time.time()
                w.mark()
                SCENARIOS[name][0](w)
                print(f'  ({name}: {time.time() - began:.0f}s)', flush=True)
            print(f'ALL PASS in {time.time() - started:.0f}s', flush=True)
        except BaseException:
            diagnose(w, slorp, models, root)
            raise
        finally:
            for watch in (w.watches if w else []):
                watch.done.set()
            for model in models.values():
                for name in list(getattr(model, 'gates', {})):
                    model.release(name)
            if slorp:
                slorp.close()
            for model in models.values():
                model.close()
            for term in cc.Terminal.spawned:
                term.close()
            if env and 'claude' in need:
                for row in json.loads(cc.claude(env, 'agents', '--json', '--all').stdout or '[]'):
                    if row.get('id'):
                        cc.claude(env, 'stop', row['id'])
                        cc.claude(env, 'rm', row['id'])
                cc.claude(env, 'daemon', 'stop', '--any')
                try:
                    cc.wait_for(lambda: cc.claude(env, 'daemon', 'status').stdout.startswith('not running'), 60,
                                'Claude Code\'s daemon for this home to exit')
                except AssertionError:
                    print('LEFT RUNNING:', cc.claude(env, 'daemon', 'status').stdout, flush=True)


def sweep_own(home, daemons):
    """After everything has been stopped the ways its own fixture stops it: end what of this run's is still there, by
    the home it was started with, and remove the directory Claude Code's daemon made in /tmp."""
    for attempt in range(3):
        left = own_processes(home)
        for pid in left:
            try:
                os.kill(pid, signal.SIGTERM if attempt < 2 else signal.SIGKILL)
            except ProcessLookupError:
                pass
        if not left:
            break
        time.sleep(2)
        print('Cleanup: ended processes of this run that were still there:', left, flush=True)
    left = own_processes(home)
    if left:
        print('LEFT RUNNING:', left, flush=True)
    for name in claude_daemon_dirs() - daemons:
        shutil.rmtree(Path('/tmp')/f'cc-daemon-{os.getuid()}'/name, ignore_errors=True)


def smoke(only):
    homes, daemons = [], claude_daemon_dirs()
    try:
        run(only, homes)
    finally:
        for home in homes:
            sweep_own(home, daemons)


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    parser.add_argument('--only', nargs='+', choices=list(SCENARIOS), help='run only these scenarios')
    smoke(parser.parse_args().only)


if __name__ == '__main__':
    main()
