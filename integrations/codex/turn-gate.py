"""Codex 0.173.0 turn gate: what ties an ended turn, and its answer, to the message Slorp sent.

A private `codex app-server` runs in an isolated home against a loopback model
scripted to answer, fail, refuse or say nothing as each prompt directs. Nothing
touches the real Codex home or an account, and no request leaves this machine.
What protocol-gate.py already asserts is not repeated here.
"""

import json
import shutil
import sys
import time

from fixture import Client, Model, app_server, configure, environment, version, wait_for, workspace


UNLOAD = 3
LIMIT = 1048576
ERROR = {'message', 'codexErrorInfo', 'additionalDetails', 'misalignment'}
TEXTS = {
    'first-prompt': '  leading spaces\n\n\nafter blank lines\r\nCRLF\ttab  \n\n  trailing  \n',
    'slash': '/review the last change',
    'at': '@README.md what is this',
    'hash': '# heading\n\n## sub',
    'bang': '!ls -la',
    'dollar': '$HOME and ${PATH}',
    'skill': '$skill-creator make one',
    'unicode': 'héllo — 日本語 \U0001F389 é ​ \u0000 end',
    'blank': '   ',
}


class Script(Model):
    """The fixture's model with steps of its own, which come after the fixture's in a prompt.

    'final TEXT' is a final answer ahead of the next step, as 'note TEXT' is commentary; 'fail CODE'
    fails the response with that error code; 'silent' is a response with nothing in it; 'plain TEXT' is
    a final message with no phase; 'refuse TEXT' is a message whose content is a refusal, and 'partly TEXT'
    one whose content is TEXT followed by a refusal. Every message the model sends is kept, with the prompt
    it answered, in answered.
    """

    OWN = ('fail', 'silent', 'plain', 'refuse', 'partly')
    FIXTURE = ('say', 'big', 'run', 'escalate', 'patch', 'ask', 'spawn', 'wait', 'hold', 'stream')

    def __init__(self):
        super().__init__()
        self.answered = []
        report = self.server.handle_error
        self.server.handle_error = lambda request, address: (
            None if isinstance(sys.exc_info()[1], ConnectionError) else report(request, address))

    def respond(self, body):
        prompt, outputs = '', 0
        for item in body.get('input', []):
            if item.get('type') == 'message' and item.get('role') == 'user':
                text = ''.join(part.get('text', '') for part in item.get('content', []) if isinstance(part, dict))
                if not text.lstrip().startswith('<'):
                    prompt, outputs = text, 0
            elif item.get('type', '').endswith('_output'):
                outputs += 1
        steps, ahead, notes = [], [], 0
        for step in (s.strip() for s in prompt.split(';;')):
            verb, _, rest = step.partition(' ')
            if verb in ('note', 'final'):
                ahead.append(self.message(rest, 'commentary' if verb == 'note' else 'final_answer'))
                notes += verb == 'note'
            elif verb in self.OWN + self.FIXTURE:
                steps.append((verb, rest, ahead, notes))
                ahead, notes = [], 0
        if not steps or outputs >= len(steps):
            out = super().respond(body)
        else:
            verb, rest, ahead, notes = steps[outputs]
            if verb == 'fail':
                out = 0, ahead, None, (('fail', rest), '')
            elif verb == 'silent':
                out = 0, ahead, None, None
            elif verb == 'plain':
                out = 0, ahead + [{k: v for k, v in self.message(rest).items() if k != 'phase'}], None, None
            elif verb in ('refuse', 'partly'):
                content = [{'type': 'output_text', 'text': rest}] if verb == 'partly' else []
                content.append({'type': 'refusal', 'refusal': rest})
                out = 0, ahead + [dict(self.message(''), content=content)], None, None
            else:
                delay, items, gate, stream = super().respond(body)
                out = delay, ahead + items[notes:], gate, stream
        with self.lock:
            self.answered.append((prompt, [i['content'][0].get('text', i['content'][0].get('refusal'))
                                           for i in out[1] if i['type'] == 'message']))
        return out

    def stream(self, send, pieces, pause):
        if pieces[0] != 'fail':
            return super().stream(send, pieces, pause)
        send({'type': 'response.failed', 'response': {'id': 'resp_fixture', 'status': 'failed', 'error': {
            'code': pieces[1], 'message': f'fixture failure {pieces[1]}'}}})
        raise ConnectionResetError('nothing follows a failed response')

    def said(self, prompt):
        with self.lock:
            return [texts for asked, texts in self.answered if asked == prompt]


def passed(text):
    print('PASS:', text, flush=True)


def text_input(text):
    return [{'type': 'text', 'text': text}]


class Gate:
    def __init__(self, codex, root, env, model, socket):
        self.codex, self.root, self.env, self.model, self.socket = codex, root, env, model, socket
        self.work = root/'work'
        # The id of every turn a turn/start of this gate's was answered with.
        self.begun = []

    def thread(self, client, **params):
        return client.call('thread/start', dict({'cwd': str(self.work)}, **params))['thread']['id']

    def begin(self, client, thread, prompt, client_id=None):
        """Send a prompt with turn/start and return (mark before it, the turn it was answered with)."""
        mark, params = client.mark(), {'threadId': thread, 'input': text_input(prompt)}
        if client_id:
            params['clientUserMessageId'] = client_id
        result = client.call('turn/start', params)
        turn = result['turn']
        assert (turn['status'], turn['items'], turn['itemsView']) == ('inProgress', [], 'notLoaded'), result
        self.begun.append(turn['id'])
        return mark, turn['id']

    def asked(self, since):
        """The user inputs of each model request since a count of captured requests."""
        return [[''.join(p.get('text', '') for p in i.get('content', [])) for i in r['body']['input']
                 if i.get('type') == 'message' and i.get('role') == 'user']
                for r in self.model.captured()[since:] if r.get('body')]


def ended(client, thread, turn, mark, seconds=30):
    return client.wait('turn/completed', thread, mark, seconds,
                       where=lambda f: f['params']['turn']['id'] == turn)['params']['turn']


def heard(client, thread, mark, kind=None, event='item/completed'):
    return [(f['params']['turnId'], f['params']['item']) for f in client.seen(mark, event, thread)
            if kind is None or f['params']['item']['type'] == kind]


def full(client, thread, limit=1):
    return client.call('thread/turns/list', {'threadId': thread, 'limit': limit, 'sortDirection': 'desc',
                                             'itemsView': 'full'})['data']


def shape(items):
    return [(i['type'], i.get('clientId'), i.get('text'), i.get('phase')) for i in items]


def status(client, thread):
    return client.call('thread/read', {'threadId': thread, 'includeTurns': False})['thread']['status']


def first_prompt(gate, slorp):
    """A new thread's first prompt and the replies after it, each with a client id, as they are heard and read back."""
    (gate.work/'README.md').write_text('fixture readme\n')
    thread = gate.thread(slorp)
    for client_id, text in TEXTS.items():
        since = len(gate.model.captured())
        mark, turn = gate.begin(slorp, thread, text, client_id)
        done = ended(slorp, thread, turn, mark)
        started = [f['params']['turn'] for f in slorp.seen(mark, 'turn/started', thread)]
        assert [(t['id'], t['items'], t['itemsView']) for t in started] == [(turn, [], 'notLoaded')], started
        prompt = {'type': 'userMessage', 'clientId': client_id, 'content': [
            {'type': 'text', 'text': text, 'text_elements': []}]}
        for event in ('item/started', 'item/completed'):
            told = heard(slorp, thread, mark, 'userMessage', event)
            assert [(t, {k: i[k] for k in prompt}) for t, i in told] == [(turn, prompt)], (event, told)
        assert done['items'] and all(i['type'] == 'agentMessage' for i in done['items']), done
        assert '"clientId"' not in json.dumps(done), done
        inputs = gate.asked(since)[0]
        if client_id == 'skill':
            assert inputs[-2] == text and inputs[-1].startswith('<skill>\n<name>skill-creator</name>'), inputs[-2:]
        else:
            assert inputs[-1] == text, inputs[-1:]
    passed('a new thread\'s first prompt is a turn/start like any reply, and its client id comes back on the '
           'userMessage\'s item/started and item/completed, under the turn\'s id; turn/start\'s result and '
           'turn/started carry no items, and turn/completed carries no userMessage')
    passed('a prompt\'s text comes back exactly as sent and reaches the model exactly as sent: blank lines, CRLF, '
           'leading and trailing whitespace, whitespace alone, NUL, non-ASCII, and a leading /, @ (naming a file '
           'that exists), #, ! or $; a $ that names an installed skill also sends the model that skill after it')

    sent = {client_id: text for client_id, text in TEXTS.items()}
    views = {
        'thread/turns/list full': full(slorp, thread, len(TEXTS)),
        'thread/turns/list summary': slorp.call('thread/turns/list', {'threadId': thread, 'limit': len(TEXTS),
                                                                      'sortDirection': 'desc'})['data'],
        'thread/read': slorp.call('thread/read', {'threadId': thread, 'includeTurns': True})['thread']['turns'],
    }
    for view, turns in views.items():
        prompts = [i for t in turns for i in t['items'] if i['type'] == 'userMessage']
        assert {p['clientId']: p['content'][0]['text'] for p in prompts} == sent, view
    page = slorp.call('thread/items/list', {'threadId': thread, 'sortDirection': 'asc', 'limit': 50})['data']
    assert {e['item']['clientId']: e['item']['content'][0]['text'] for e in page
            if e['item']['type'] == 'userMessage'} == sent, page
    passed('read back, by thread/turns/list in either view, thread/read and thread/items/list, each prompt has its '
           'client id and its text exactly as sent')
    return thread


def outcomes(gate, slorp):
    """How turn/completed tells a completed turn from an interrupted one and a failed one."""
    thread = gate.thread(slorp)
    mark, turn = gate.begin(slorp, thread, 'note looking ;; run echo out ;; say all done', 'done')
    done = ended(slorp, thread, turn, mark)
    assert (done['status'], done['error']) == ('completed', None) and status(slorp, thread) == {'type': 'idle'}, done

    interrupted = []
    for prompt, at in (('run sleep 30 ;; say never', 'command'), ('final said before ;; run sleep 30 ;; say never',
                                                                  'command'), ('gate busy ;; say never', 'model')):
        mark, turn = gate.begin(slorp, thread, prompt)
        if at == 'command':
            slorp.wait('item/started', thread, mark, where=lambda f: f['params']['item']['type'] == 'commandExecution')
        else:
            wait_for(lambda: gate.model.held('busy'), what='the model to be asked')
        assert slorp.call('turn/interrupt', {'threadId': thread, 'turnId': turn}) == {}
        interrupted.append(ended(slorp, thread, turn, mark))
        assert not slorp.seen(mark, 'error', thread)
    gate.model.release('busy')
    assert [(t['status'], t['error'], t['items'], t['itemsView']) for t in interrupted] == [
        ('interrupted', None, [], 'notLoaded')] * 3, interrupted
    kept, = full(slorp, thread, 2)[1:]
    assert kept['id'] == interrupted[1]['id'] and ('agentMessage', None, 'said before', 'final_answer') in shape(
        kept['items']), kept
    passed('an interrupted turn ends with status interrupted and error null, whether a command or the model was '
           'running; its turn/completed carries no items even when it had given a final answer, which a read '
           'still has')

    for prompt, info in (('fail invalid_prompt', 'other'), ('fail insufficient_quota', 'usageLimitExceeded'),
                         ('fail cyber_policy', 'cyberPolicy'), ('fail bio_policy', 'bioPolicy'),
                         ('fail misalignment_policy_violation', 'misalignmentPolicyViolation'),
                         ('final partial ;; run echo hi ;; fail invalid_prompt', 'other')):
        mark, turn = gate.begin(slorp, thread, prompt)
        failed = ended(slorp, thread, turn, mark)
        assert failed['status'] == 'failed' and set(failed['error']) == ERROR, failed
        assert failed['error']['codexErrorInfo'] == info and (failed['items'], failed['itemsView']) == (
            [], 'notLoaded'), failed
        told = [f['params'] for f in slorp.seen(mark, 'error', thread)]
        assert told == [{'threadId': thread, 'turnId': turn, 'error': failed['error'], 'willRetry': False}], told
        assert failed['error']['message'], failed
        latest, = slorp.call('thread/turns/list', {'threadId': thread, 'limit': 1, 'sortDirection': 'desc',
                                                    'itemsView': 'summary'})['data']
        assert (latest['id'], latest['status'], latest['error']) == (turn, 'failed', failed['error']), latest
        assert status(slorp, thread) == {'type': 'systemError'}
    kept, = full(slorp, thread)
    assert ('agentMessage', None, 'partial', 'final_answer') in shape(kept['items']), kept
    summary, = slorp.call('thread/turns/list', {'threadId': thread, 'limit': 1, 'sortDirection': 'desc'})['data']
    assert summary['items'][-1]['text'] == 'partial', summary
    passed('a failed turn ends with status failed and error {message, codexErrorInfo, additionalDetails, '
           'misalignment}, after one error notification for its turn with willRetry false; the thread is then '
           'systemError, and turn/completed carries no items even when it had given a final answer')
    passed('the error message survives in the latest turn read back in summary view after a failure')
    passed('a response that fails with a policy code (cyber_policy, bio_policy, misalignment_policy_violation) is a '
           'failed turn like any other, told apart only by codexErrorInfo: cyberPolicy, bioPolicy, '
           'misalignmentPolicyViolation')

    mark, turn = gate.begin(slorp, thread, 'fail server_error')
    failed = ended(slorp, thread, turn, mark, 60)
    told = [f['params'] for f in slorp.seen(mark, 'error', thread)]
    retries = [t for t in told if t['willRetry']]
    assert [t['error']['message'] for t in retries] == [f'Reconnecting... {n}/5' for n in range(1, 6)], told
    assert all('responseStreamDisconnected' in t['error']['codexErrorInfo'] and t['turnId'] == turn
               for t in retries), retries
    assert told[-1]['willRetry'] is False and told[-1]['error'] == failed['error'], told
    assert failed['status'] == 'failed' and failed['error']['codexErrorInfo'] == 'other', failed
    assert len(slorp.seen(mark, 'turn/completed', thread)) == 1
    passed('a model error Codex retries is told by an error notification with willRetry true for each attempt, '
           'within the one turn; only turn/completed ends it')

    for prompt in ('refuse I will not do that', 'partly I did some of it'):
        mark, turn = gate.begin(slorp, thread, prompt)
        refused = ended(slorp, thread, turn, mark)
        assert (refused['status'], refused['error'], refused['items'], refused['itemsView']) == (
            'completed', None, [], 'notLoaded'), refused
        assert not heard(slorp, thread, mark, 'agentMessage')
        assert gate.model.said(prompt) == [[prompt.partition(' ')[2]]]
        assert shape(full(slorp, thread)[0]['items']) == [('userMessage', None, None, None)]
    passed('a message the model sends as a refusal becomes no item at all, and so does one with text ahead of its '
           'refusal: the turn is completed, with error null and nothing to read as its answer')

    mark, turn = gate.begin(slorp, thread, 'say recovered')
    assert ended(slorp, thread, turn, mark)['status'] == 'completed' and status(slorp, thread) == {'type': 'idle'}
    mark, turn = gate.begin(slorp, thread, 'fail context_length_exceeded')
    failed = ended(slorp, thread, turn, mark)
    assert (failed['status'], failed['error']['codexErrorInfo']) == ('failed', 'contextWindowExceeded'), failed
    mark, turn = gate.begin(slorp, thread, 'say after the window', 'after-window')
    after = ended(slorp, thread, turn, mark)
    kinds = [(t, i['type'], i.get('clientId')) for t, i in heard(slorp, thread, mark)]
    assert kinds == [(turn, 'contextCompaction', None), (turn, 'userMessage', 'after-window'),
                     (turn, 'agentMessage', None)], kinds
    assert [t['id'] for t in (f['params']['turn'] for f in slorp.seen(mark, 'turn/started', thread))] == [turn]
    assert after['status'] == 'completed' and after['items'][0]['text'] == 'after the window', after
    passed('the next turn after a failure runs as any other and the thread is idle again; after a context-window '
           'failure that turn compacts first, inside itself, so its first item is a contextCompaction ahead of its '
           'userMessage')


def answers(gate, slorp):
    """What turn/completed carries as a turn's answer, beside the items heard and the turn read back."""
    thread = gate.thread(slorp)
    cases = [
        # prompt, turn/completed's items, the last agent message heard, the summary view's last item
        ('note looking ;; run echo out ;; say all done', [('all done', 'final_answer')], 'all done', 'all done'),
        ('final first ;; run echo hi ;; say second', [('second', 'final_answer')], 'second', 'second'),
        ('stream 4', [(''.join(Model.pieces(4)), 'final_answer')], ''.join(Model.pieces(4)), ''.join(Model.pieces(4))),
        ('plain no phase', [('no phase', None)], 'no phase', 'no phase'),
        ('final first ;; run echo hi ;; plain second', [('second', None)], 'second', 'first'),
        ('say', [], '', ''),
        ('final early ;; run echo hi ;; say', [('early', 'final_answer')], '', ''),
        ('final early ;; run echo hi ;; note after ;; silent', [('early', 'final_answer')], 'after', 'early'),
        ('run echo hi ;; silent', [], None, None),
        ('note thinking ;; silent', [], 'thinking', None),
    ]
    for prompt, carried, last, summarized in cases:
        mark, turn = gate.begin(slorp, thread, prompt)
        done = ended(slorp, thread, turn, mark)
        assert done['status'] == 'completed' and done['itemsView'] == ('summary' if carried else 'notLoaded'), done
        assert [(i['type'], i['text'], i['phase']) for i in done['items']] == [
            ('agentMessage', text, phase) for text, phase in carried], (prompt, done['items'])
        messages = [i for _, i in heard(slorp, thread, mark, 'agentMessage')]
        assert (messages[-1]['text'] if messages else None) == last, (prompt, messages)
        assert [i['id'] for i in done['items']] == [i['id'] for i in messages if i['text'] == (
            carried[0][0] if carried else None)], (prompt, done['items'], messages)
        kept, = full(slorp, thread)
        assert [(i['id'], i['text'], i['phase']) for i in kept['items'] if i['type'] == 'agentMessage'] == [
            (i['id'], i['text'], i['phase']) for i in messages], (prompt, kept)
        summary, = slorp.call('thread/turns/list', {'threadId': thread, 'limit': 1, 'sortDirection': 'desc'})['data']
        tail = summary['items'][-1]
        assert (tail['text'] if tail['type'] == 'agentMessage' else None) == summarized, (prompt, summary)
    passed('turn/completed of a completed turn carries as its items at most one agentMessage: the latest one '
           'that is not empty and not commentary, whatever came after it in the turn; a message without a phase '
           'counts, alone or after a final answer; it carries none when the turn said nothing else')
    passed('so a turn whose final message is empty, or whose last act is a command or commentary, carries an '
           'earlier final answer of its own where it gave one, and nothing where it did not; turn/completed\'s '
           'itemsView is summary when it carries one and notLoaded when it carries none')
    passed('the summary view of the same turn read back ends with its latest final_answer, empty or not, or with '
           'none, its latest message without a phase; never commentary: it disagrees with turn/completed for a turn '
           'whose final message is empty, and for one with a message without a phase after a final answer')


def joining(gate, slorp):
    """A prompt sent while a turn runs, and which answer the turn then ends with."""
    thread = gate.thread(slorp)
    mark, turn = gate.begin(slorp, thread, 'gate joined ;; say answer A', 'join-a')
    wait_for(lambda: gate.model.held('joined'), what='the model to be asked')
    _, again = gate.begin(slorp, thread, 'say answer B', 'join-b')
    assert again == turn
    gate.model.release('joined')
    done = ended(slorp, thread, turn, mark)
    assert [f['params']['turn']['id'] for f in slorp.seen(mark, 'turn/started', thread)] == [turn]
    assert [(i['text'], i['phase']) for i in done['items']] == [('answer B', 'final_answer')], done
    assert gate.model.said('gate joined ;; say answer A') == [['answer A']], gate.model.answered[-3:]
    assert shape(full(slorp, thread)[0]['items']) == [
        ('userMessage', 'join-a', None, None), ('userMessage', 'join-b', None, None),
        ('agentMessage', None, 'answer B', 'final_answer')]
    passed('a prompt sent while the model is answering joins the turn: turn/start answers with the running turn\'s '
           'id and no turn/started follows; the answer then being written is dropped unseen, and the turn ends '
           'with the answer to the joined prompt')

    mark, turn = gate.begin(slorp, thread, 'run sleep 2 ;; say answer C', 'join-c')
    slorp.wait('item/started', thread, mark, where=lambda f: f['params']['item']['type'] == 'commandExecution')
    assert gate.begin(slorp, thread, 'say answer D', 'join-d')[1] == turn
    done = ended(slorp, thread, turn, mark)
    assert [i['text'] for i in done['items']] == ['answer D'], done
    assert [(t, i['clientId']) for t, i in heard(slorp, thread, mark, 'userMessage')] == [
        (turn, 'join-c'), (turn, 'join-d')]

    mark = slorp.mark()
    first = slorp.request('turn/start', {'threadId': thread, 'input': text_input('say pipelined A'),
                                         'clientUserMessageId': 'pipe-a'})
    second = slorp.request('turn/start', {'threadId': thread, 'input': text_input('say pipelined B'),
                                          'clientUserMessageId': 'pipe-b'})
    turn, other = (slorp.result(request)['turn']['id'] for request in (first, second))
    gate.begun += [turn, other]
    assert other == turn
    done = ended(slorp, thread, turn, mark)
    assert [i['text'] for i in done['items']] == ['pipelined B'], done
    assert [i['clientId'] for _, i in heard(slorp, thread, mark, 'userMessage')] == ['pipe-a', 'pipe-b']
    passed('so does one sent during a command, and one sent right behind the first before any answer: each is '
           'heard under the running turn\'s id with its own client id, and turn/completed carries only the answer '
           'that followed the last of them')

    joined = 0
    for n in range(3):
        mark, turn = gate.begin(slorp, thread, f'say race A{n}', f'race-a{n}')
        slorp.wait('item/completed', thread, mark, where=lambda f: f['params']['item']['type'] == 'agentMessage')
        _, other = gate.begin(slorp, thread, f'say race B{n}', f'race-b{n}')
        if other == turn:
            joined += 1
            done = ended(slorp, thread, turn, mark)
            assert [i['text'] for i in done['items']] == [f'race B{n}'], done
            assert [i['text'] for _, i in heard(slorp, thread, mark, 'agentMessage')] == [f'race A{n}', f'race B{n}']
        else:
            assert [i['text'] for i in ended(slorp, thread, turn, mark)['items']] == [f'race A{n}']
            assert [i['text'] for i in ended(slorp, thread, other, mark)['items']] == [f'race B{n}']
    print(f'  a prompt sent once the first had its final answer, before turn/completed: joined {joined} of 3',
          flush=True)
    assert joined, 'none of the three joined: the window between a final answer and turn/completed has closed'
    passed('a prompt sent after the turn has given its final answer but before turn/completed still joins it, '
           'and the turn then ends with the answer to that prompt: the turn\'s first answer is never carried')

    mark, turn = gate.begin(slorp, thread, 'say behind A', 'behind-a')
    assert [i['text'] for i in ended(slorp, thread, turn, mark)['items']] == ['behind A']
    mark, other = gate.begin(slorp, thread, 'say behind B', 'behind-b')
    assert other != turn and [i['text'] for i in ended(slorp, thread, other, mark)['items']] == ['behind B']
    assert [f['params']['turn']['id'] for f in slorp.seen(mark, 'turn/started', thread)] == [other]
    passed('a prompt sent once turn/completed has arrived begins a turn of its own, and each turn/completed '
           'carries its own turn\'s answer')

    mark, turn = gate.begin(slorp, thread, 'gate oversized ;; say answer E', 'join-e')
    wait_for(lambda: gate.model.held('oversized'), what='the model to be asked')
    refused = slorp.call('turn/start', {'threadId': thread, 'input': text_input('x' * (LIMIT + 1)),
                                        'clientUserMessageId': 'join-f'})
    assert refused['error']['data'] == {'input_error_code': 'input_too_large', 'max_chars': LIMIT,
                                        'actual_chars': LIMIT + 1}, refused
    gate.model.release('oversized')
    assert [i['text'] for i in ended(slorp, thread, turn, mark)['items']] == ['answer E']
    assert [i['clientId'] for _, i in heard(slorp, thread, mark, 'userMessage')] == ['join-e']
    passed('a prompt over the size limit sent while a turn runs is refused as a first prompt would be, and the '
           'running turn is untouched')


def late_subscriber(gate, slorp):
    """A client that subscribes in the middle of a turn: what it hears of the turn, and what it can read."""
    thread = gate.thread(slorp)
    mark, turn = gate.begin(slorp, thread, 'gate late ;; say late answer', 'late')
    wait_for(lambda: gate.model.held('late'), what='the model to be asked')
    late = Client(gate.socket, 'late')
    since = late.mark()
    resumed = late.call('thread/resume', {'threadId': thread})['thread']['turns'][-1]
    assert (resumed['id'], resumed['status'], resumed['itemsView']) == (turn, 'inProgress', 'full'), resumed
    assert shape(resumed['items']) == [('userMessage', 'late', None, None)], resumed
    page = late.call('thread/items/list', {'threadId': thread, 'sortDirection': 'desc', 'limit': 1})['data']
    assert [(e['turnId'], e['item']['clientId']) for e in page] == [(turn, 'late')], page
    gate.model.release('late')
    done = ended(late, thread, turn, since)
    assert [i['text'] for i in done['items']] == ['late answer'], done
    assert not late.seen(since, 'turn/started', thread) and not heard(late, thread, since, 'userMessage')
    late.close()
    passed('a client that subscribes mid-turn hears turn/completed under the turn\'s id without turn/started or '
           'the prompt\'s items, and reads the running turn\'s prompt and client id from thread/resume and '
           'thread/items/list')


def size(gate, slorp):
    """The largest first prompt that starts a thread's first turn, and what one larger meets."""
    head = 'say big prompt ok ;; '
    for label, prompt in (('200,000 bytes', head + ('a line of the first prompt\n' * 8000)[:200000 - len(head)]),
                          (f'{LIMIT} characters', head + 'x' * (LIMIT - len(head))),
                          (f'{LIMIT} characters outside the BMP', head + '\U0001F389' * (LIMIT - len(head)))):
        thread = gate.thread(slorp)
        since = len(gate.model.captured())
        mark, turn = gate.begin(slorp, thread, prompt, 'big')
        done = ended(slorp, thread, turn, mark, 120)
        assert done['status'] == 'completed' and [i['text'] for i in done['items']] == ['big prompt ok'], label
        assert [i['content'][0]['text'] == prompt for _, i in heard(slorp, thread, mark, 'userMessage')] == [True]
        assert gate.asked(since)[0][-1] == prompt, label
        kept, = full(slorp, thread)
        assert kept['items'][0]['content'][0]['text'] == prompt, label
        slorp.call('thread/unsubscribe', {'threadId': thread})
    passed(f'a first prompt of 200,000 bytes starts a thread\'s first turn, and so does one of {LIMIT} characters, '
           'in ASCII or in four-byte characters; each comes back whole, reaches the model whole and reads back whole')

    for over in ('x' * (LIMIT + 1), '\U0001F389' * (LIMIT + 1)):
        thread = gate.thread(slorp)
        mark = slorp.mark()
        refused = slorp.call('turn/start', {'threadId': thread, 'input': text_input(over),
                                            'clientUserMessageId': 'big'})
        assert refused['error'] == {
            'code': -32602, 'message': f'Input exceeds the maximum length of {LIMIT} characters.',
            'data': {'input_error_code': 'input_too_large', 'max_chars': LIMIT, 'actual_chars': LIMIT + 1}}, refused
        slorp.quiet('turn/started', thread, mark, 1)
        assert status(slorp, thread) == {'type': 'idle'} and thread in slorp.call('thread/loaded/list', {})['data']
        slorp.call('thread/unsubscribe', {'threadId': thread})
    passed(f'one character more is refused by turn/start with error -32602, "Input exceeds the maximum length of '
           f'{LIMIT} characters.", data input_too_large with max_chars and actual_chars; the limit counts code '
           'points, not bytes or UTF-16 units; no turn starts and the thread is left idle')


def identity(gate, slorp):
    """A thread's id across many turns, a compaction, and unloading and reloading. Returns what is read back."""
    thread = gate.thread(slorp)
    for n in range(10):
        mark, turn = gate.begin(slorp, thread, f'say turn {n}', f'many-{n}')
        ended(slorp, thread, turn, mark)
        assert {f['params']['threadId'] for f in slorp.seen(mark, thread=None) if 'threadId' in f['params']} == {thread}

    mark = slorp.mark()
    assert slorp.call('thread/compact/start', {'threadId': thread}) == {}
    compacted = slorp.wait('turn/started', thread, mark)['params']['turn']
    done = ended(slorp, thread, compacted['id'], mark)
    assert compacted['id'] not in gate.begun and (done['status'], done['error'], done['items'], done['itemsView']) == (
        'completed', None, [], 'notLoaded'), done
    assert [i['type'] for _, i in heard(slorp, thread, mark)] == ['contextCompaction'], heard(slorp, thread, mark)
    assert [i['type'] for _, i in heard(slorp, thread, mark, event='item/started')] == ['contextCompaction']
    mark, turn = gate.begin(slorp, thread, 'say after compaction', 'after-compaction')
    assert [i['text'] for i in ended(slorp, thread, turn, mark)['items']] == ['after compaction']
    assert status(slorp, thread) == {'type': 'idle'} and full(slorp, thread)[0]['id'] == turn
    passed('a thread keeps its id across many turns and a compaction; a compaction asked for with '
           'thread/compact/start is a turn of its own whose turn/completed (completed, error null, no items, '
           'itemsView notLoaded) is the same as that of a turn that said nothing; only its items tell it apart, a '
           'contextCompaction and no userMessage, so no client id; and its id is one no turn/start gave')

    other = gate.thread(slorp, config={'model_auto_compact_token_limit': 20})
    mark, turn = gate.begin(slorp, other, 'note step ;; run echo 0 ;; say automatic', 'automatic')
    done = ended(slorp, other, turn, mark)
    assert [f['params']['turn']['id'] for f in slorp.seen(mark, 'turn/started', other)] == [turn]
    kinds = [(t, i['type']) for t, i in heard(slorp, other, mark)]
    assert kinds[:3] == [(turn, 'userMessage'), (turn, 'agentMessage'), (turn, 'commandExecution')], kinds
    assert (turn, 'contextCompaction') in kinds[3:] and kinds[-1] == (turn, 'agentMessage'), kinds
    assert heard(slorp, other, mark, 'userMessage')[0][1]['clientId'] == 'automatic' and done['status'] == 'completed'
    passed('a compaction Codex makes on its own happens inside the turn of the prompt that needed it, which keeps '
           'its id and its client id; no turn of its own is started')

    before = full(slorp, thread, 50)
    mark = slorp.mark()
    assert slorp.call('thread/unsubscribe', {'threadId': thread}) == {'status': 'unsubscribed'}
    slorp.wait('thread/closed', thread, mark, UNLOAD + 5)
    assert status(slorp, thread) == {'type': 'notLoaded'}
    resumed = slorp.call('thread/resume', {'threadId': thread})['thread']
    assert resumed['id'] == thread
    again = full(slorp, thread, 50)
    assert [(t['id'], t['status'], shape(t['items'])) for t in again] == [
        (t['id'], t['status'], shape(t['items'])) for t in before], 'the turns read back changed across a reload'
    assert [t['id'] for t in resumed['turns']] == [t['id'] for t in reversed(before)]
    mark, turn = gate.begin(slorp, thread, 'say after reload', 'after-reload')
    assert ended(slorp, thread, turn, mark)['status'] == 'completed' and full(slorp, thread)[0]['id'] == turn
    passed('unloaded and loaded again, a thread has the same id and the same turns, each with its id, status, '
           'items and client ids, and goes on under that id')
    return thread, full(slorp, thread, 50)


def one_end_per_turn(gate, slorp):
    started = [f['params']['turn']['id'] for f in slorp.seen(0, 'turn/started')]
    completed = [f['params']['turn']['id'] for f in slorp.seen(0, 'turn/completed')]
    assert len(set(started)) == len(started) and sorted(started) == sorted(completed), (started, completed)
    assert set(gate.begun) <= set(started), set(gate.begun) - set(started)
    passed(f'over {len(started)} turns, each turn/started was followed by exactly one turn/completed under the same '
           'id, and every id turn/start answered with was one of them')


def restarted(gate, kept):
    thread, before = kept
    with app_server(gate.codex, gate.root, gate.env, 'again') as socket:
        fresh = Client(socket, 'slorp-gate')
        assert [(t['id'], t['status'], shape(t['items'])) for t in full(fresh, thread, 50)] == [
            (t['id'], t['status'], shape(t['items'])) for t in before]
        fresh.close()
    passed('a new app server on the same home reads the thread back with the same turns and client ids')


def turns(codex):
    with workspace() as root:
        env = environment(root)
        version(codex, env)
        model = Script()
        configure(env, model, extra=f'thread_unload_delay_secs = {UNLOAD}')
        try:
            with app_server(codex, root, env) as socket:
                gate = Gate(codex, root, env, model, socket)
                slorp = Client(socket, 'slorp-gate')
                first_prompt(gate, slorp)
                outcomes(gate, slorp)
                answers(gate, slorp)
                joining(gate, slorp)
                late_subscriber(gate, slorp)
                size(gate, slorp)
                kept = identity(gate, slorp)
                one_end_per_turn(gate, slorp)
                slorp.close()
            restarted(gate, kept)
        except BaseException:
            for log in sorted(root.glob('*.log')):
                print(f'=== {log.name} ===\n' + log.read_text()[-3000:], flush=True)
            raise
        finally:
            model.close()


def main():
    codex = shutil.which('codex')
    assert codex, 'codex is not on PATH'
    started = time.time()
    turns(codex)
    print(f'turn gate passed in {time.time() - started:.0f}s', flush=True)


if __name__ == '__main__':
    main()
