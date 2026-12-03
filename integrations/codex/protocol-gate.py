"""Codex 0.173.0 protocol gate: what Slorp's adapter relies on, asserted against a real app server.

A private `codex app-server` stands in for the daemon, a `codex --remote`
terminal is one of its clients, and the model is a loopback fixture. Nothing
touches the real Codex home or an account.
"""

import argparse
import json
import os
from pathlib import Path
import shutil
import time

from fixture import (Client, Model, Terminal, app_server, configure, environment, policy, policy_text, thread_of,
                     version, wait_for, workspace)


UNLOAD = 3
PROFILES = {'readOnly': {'id': ':read-only', 'extends': None}, 'workspaceWrite': {'id': ':workspace', 'extends': None}}
# What a Slorp profile's sandbox and approvals ask of thread/start, and how its answer names each.
SANDBOXES = {'read-only': 'readOnly', 'workspace-write': 'workspaceWrite'}
APPROVALS = {'ask': {'approvalPolicy': 'on-request', 'approvalsReviewer': 'user'},
             'auto-review': {'approvalPolicy': 'on-request', 'approvalsReviewer': 'auto_review'},
             'never': {'approvalPolicy': 'never'}}
ASKED = ('item/commandExecution/requestApproval', 'item/fileChange/requestApproval', 'item/permissions/requestApproval')


def overrides(sandbox, approvals):
    """The fields of thread/start a profile with this sandbox and approvals sends, each empty for none."""
    params = dict(APPROVALS[approvals]) if approvals else {}
    if sandbox:
        params['sandbox'] = sandbox
    return params


def answers(started, sandbox, approvals):
    """Whether a thread/start or thread/resume answer has the sandbox and approvals asked for."""
    if sandbox and started['sandbox']['type'] != SANDBOXES[sandbox]:
        return False
    return all(started.get(key) == value for key, value in (APPROVALS[approvals] if approvals else {}).items())


def passed(text):
    print('PASS:', text, flush=True)


def text_input(text):
    return [{'type': 'text', 'text': text}]


def squeezed(text):
    return ''.join(text.split())


def start(client, directory):
    result = client.call('thread/start', {'cwd': str(directory)})
    return result['thread']['id'], result


def run(client, thread, prompt, **extra):
    """Start a turn and return (mark before it, turn id)."""
    mark = client.mark()
    result = client.call('turn/start', dict({'threadId': thread, 'input': text_input(prompt)}, **extra))
    return mark, result['turn']['id']


def finish(client, thread, mark, seconds=30):
    return client.wait('turn/completed', thread, mark, seconds)['params']['turn']


def items(client, thread, mark, kind=None, event='item/completed'):
    return [f['params']['item'] for f in client.seen(mark, event, thread)
            if kind is None or f['params']['item']['type'] == kind]


def full_turns(client, thread, limit=1):
    return client.call('thread/turns/list', {'threadId': thread, 'limit': limit, 'sortDirection': 'desc',
                                             'itemsView': 'full'})['data']


def handshake(slorp, peer):
    assert slorp.headers['x-codex-websocket-max-unfragmented-message-bytes'] == '16777216', slorp.headers
    assert slorp.hello['userAgent'].startswith('slorp-gate/0.173.0 '), slorp.hello
    assert peer.hello['userAgent'].startswith('slorp-gate/0.173.0 '), peer.hello
    assert peer.hello['userAgent'].rstrip(')').endswith('(peer; 0.0.0'), peer.hello
    passed('WebSocket upgrade on the Unix socket; the first client to initialize names the process for every client')


def terminal_session(gate, slorp, peer):
    """A terminal's session as an unsubscribed client sees it, before and after its first turn."""
    mark = slorp.mark()
    terminal = Terminal([gate.codex, '--remote', f'unix://{gate.socket}'], gate.work, gate.env)
    started = slorp.wait('thread/started', since=mark)['params']['thread']
    thread = started['id']
    assert started['ephemeral'] is False and started['parentThreadId'] is None, started
    assert started['status'] == {'type': 'idle'} and started['cwd'] == str(gate.work), started
    assert thread in slorp.call('thread/loaded/list', {})['data']
    terminal.wait('AskCodextodoanything')
    passed('a terminal session is broadcast to a client that never subscribed, and is in the loaded list')

    refused = slorp.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
    assert 'no rollout found' in refused['error']['message'], refused
    unread = slorp.call('thread/turns/list', {'threadId': thread, 'limit': 1})
    assert 'not materialized yet' in unread['error']['message'], unread
    assert slorp.call('thread/read', {'threadId': thread, 'includeTurns': False})['thread']['id'] == thread
    passed('before its first turn a thread can be read but not subscribed to or paged by another client')

    mark, screen = slorp.mark(), terminal.mark()
    slorp.call('turn/start', {'threadId': thread, 'input': text_input('say reply from the page'),
                              'clientUserMessageId': 'reply-1'})
    wait_for(lambda: 'replyfromthepage' in squeezed(terminal.text(screen)).replace('sayreplyfromthepage', ''),
             what='the answer on the terminal')
    assert 'sayreplyfromthepage' in squeezed(terminal.text(screen))
    slorp.wait('thread/status/changed', thread, mark, where=lambda f: f['params']['status'] == {'type': 'idle'})
    assert not slorp.seen(mark, 'turn/completed', thread), 'an unsubscribed client received turn events'
    passed('turn/start from an unsubscribed client reaches a fresh terminal session as the user\'s prompt')

    named = slorp.wait('thread/name/updated', thread, mark)
    helpers = [f['params']['thread'] for f in slorp.seen(mark, 'thread/started')]
    assert helpers and all(h['ephemeral'] and h['id'] != thread for h in helpers), helpers
    for helper in helpers:
        slorp.wait('thread/closed', helper['id'], mark)
    assert named['params']['threadName'], named
    passed('titling runs in an ephemeral helper thread, which is broadcast and must not be listed')

    mark, away, screen = slorp.mark(), peer.mark(), terminal.mark()
    request = slorp.request('thread/resume', {'threadId': thread, 'excludeTurns': True})
    resumed = slorp.result(request)
    assert resumed['thread']['id'] == thread and resumed['approvalPolicy'], resumed
    echo = slorp.wait('thread/goal/cleared', thread, mark)
    order = [f for f in slorp.frames[mark:] if f is echo or (f.get('id') == request and 'method' not in f)]
    assert order[-1] is echo, 'a client\'s own goal echo came before its resume response'
    peer.wait('thread/goal/cleared', thread, away)
    time.sleep(1.5)
    assert squeezed(terminal.text(screen)) == '', terminal.text(screen)
    passed('subscribing echoes goal state to every client, after the subscriber\'s own response; '
           'the terminal draws nothing')
    return terminal, thread


def live_turn(gate, slorp, peer, terminal, thread):
    mark = slorp.mark()
    terminal.enter('note looking ;; run echo fixture-output ;; say all done')
    turn = finish(slorp, thread, mark)
    prompt, = items(slorp, thread, mark, 'userMessage')
    assert prompt['content'][0]['text'] == 'note looking ;; run echo fixture-output ;; say all done', prompt
    assert prompt['startedAtMs'] and prompt['clientId'] not in (None, '', 'reply-1'), prompt
    note, final = items(slorp, thread, mark, 'agentMessage')
    assert (note['text'], note['phase']) == ('looking', 'commentary'), note
    assert (final['text'], final['phase']) == ('all done', 'final_answer'), final
    command, = items(slorp, thread, mark, 'commandExecution')
    assert command['status'] == 'completed' and command['exitCode'] == 0, command
    assert command['aggregatedOutput'] == 'fixture-output\n', command
    assert turn['status'] == 'completed' and [i['text'] for i in turn['items']] == ['all done'], turn
    usage = slorp.seen(mark, 'thread/tokenUsage/updated', thread)[-1]['params']['tokenUsage']
    assert usage['last'] == {'totalTokens': 15, 'inputTokens': 12, 'cachedInputTokens': 4,
                             'cacheWriteInputTokens': 0, 'outputTokens': 3, 'reasoningOutputTokens': 0}, usage
    assert usage['total']['totalTokens'] > usage['last']['totalTokens'] and 'modelContextWindow' in usage, usage
    passed('a subscriber follows a terminal\'s turn: prompt, commentary, command, final answer, usage; '
           'the terminal gives its prompts client ids of its own')

    mark = peer.mark()
    peer.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
    peer.wait('thread/goal/cleared', thread, mark)
    peer.quiet('thread/tokenUsage/updated', thread, mark, 1)
    passed('usage is not replayed to a client that subscribes to a loaded thread')


def approvals(gate, slorp, peer, terminal, thread):
    """A command approval offered to every subscriber, decided by the first to answer."""
    for winner, late, target in ((peer, slorp, 'declined'), (slorp, peer, 'completed')):
        marker = gate.root/f'escalated-{target}'
        marks = {slorp: slorp.mark(), peer: peer.mark()}
        screen = terminal.mark()
        run(slorp, thread, f'escalate touch {marker} ;; say after the prompt')
        asked = slorp.wait('item/commandExecution/requestApproval', thread, marks[slorp])
        same = peer.wait('item/commandExecution/requestApproval', thread, marks[peer])
        assert asked['id'] == same['id'] and asked['params'] == same['params'], (asked, same)
        params = asked['params']
        assert params['kind'] == 'command' and str(marker) in params['command'], params
        assert params['reason'] == 'The fixture asks to run this unsandboxed.', params
        assert not params.get('approvalId') and not params.get('networkApprovalContext'), params
        assert 'accept' in params['availableDecisions'] and 'cancel' in params['availableDecisions'], params
        assert 'decline' not in params['availableDecisions'], params
        flagged = slorp.wait('thread/status/changed', thread, marks[slorp],
                             where=lambda f: f['params']['status'].get('activeFlags') == ['waitingOnApproval'])
        assert flagged
        terminal.wait(squeezed(f'touch {marker}')[:40], screen)

        latecomer = Client(gate.socket, 'latecomer')
        mark = latecomer.mark()
        latecomer.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
        replayed = latecomer.wait('item/commandExecution/requestApproval', thread, mark)
        assert replayed['id'] == asked['id'] and replayed['params'] == params, replayed

        winner.respond(asked, {'decision': 'decline' if target == 'declined' else 'accept'})
        for other in (late, latecomer):
            resolved = other.wait('serverRequest/resolved', thread, 0,
                                  where=lambda f: f['params']['requestId'] == asked['id'])
            assert set(resolved['params']) == {'threadId', 'requestId'}, resolved
        late.respond(asked, {'decision': 'accept' if target == 'declined' else 'decline'})
        turn = finish(slorp, thread, marks[slorp])
        command, = items(slorp, thread, marks[slorp], 'commandExecution')
        assert command['status'] == target and marker.exists() == (target == 'completed'), command
        assert turn['status'] == 'completed' and turn['items'][-1]['text'] == 'after the prompt', turn
        latecomer.close()
    passed('a command approval goes to every subscriber and replays to a later one under the same id; '
           'the first answer decides, a decline lets the turn continue, and resolved names no winner')
    passed('availableDecisions is sent to a client that did not ask for experimental fields, '
           'and offers accept and cancel but not decline')

    marker = gate.root/'escalated-cancelled'
    mark = slorp.mark()
    run(slorp, thread, f'escalate touch {marker} ;; say after the prompt')
    asked = slorp.wait('item/commandExecution/requestApproval', thread, mark)
    assert 'cancel' in asked['params']['availableDecisions'], asked
    requests = len(gate.model.captured())
    slorp.respond(asked, {'decision': 'cancel'})
    turn = finish(slorp, thread, mark)
    command, = items(slorp, thread, mark, 'commandExecution')
    assert turn['status'] == 'interrupted' and command['status'] == 'declined' and not marker.exists(), (turn, command)
    assert not [i for i in items(slorp, thread, mark, 'agentMessage') if i['text'] == 'after the prompt']
    time.sleep(1)
    assert len(gate.model.captured()) == requests, 'the model was asked to continue after a cancel'
    passed('the offered deny, cancel, refuses the command and ends the turn: the next step never runs')
    peer.call('thread/unsubscribe', {'threadId': thread})


def file_change(gate, slorp, thread):
    target = gate.work/'gate.txt'
    mark, turn = run(slorp, thread, 'patch gate.txt ;; say patched')
    asked = slorp.wait('item/fileChange/requestApproval', thread, mark)
    assert asked['params']['grantRoot'] is None and set(asked['params']) == {
        'threadId', 'turnId', 'itemId', 'startedAtMs', 'reason', 'grantRoot'}, asked
    before = [f for f in slorp.frames[mark:slorp.frames.index(asked)] if f.get('method') == 'item/started'
              and f['params']['item']['type'] == 'fileChange']
    change, = before
    assert change['params']['item']['id'] == asked['params']['itemId'], change
    assert change['params']['item']['changes'] == [{'path': str(target), 'kind': {'type': 'add'},
                                                    'diff': 'fixture line\n'}], change

    again = slorp.call('turn/start', {'threadId': thread, 'input': text_input('say joined while it waited'),
                                      'clientUserMessageId': 'reply-pending'})
    assert again['turn']['id'] == turn, again
    slorp.quiet('serverRequest/resolved', thread, mark, 1)
    assert not target.exists()
    slorp.respond(asked, {'decision': 'accept'})
    done = finish(slorp, thread, mark)
    assert target.read_text() == 'fixture line\n' and done['items'][-1]['text'] == 'joined while it waited', done
    kinds = [(i['type'], i.get('clientId'), i.get('status')) for i in full_turns(slorp, thread)[0]['items']]
    assert kinds == [('userMessage', None, None), ('fileChange', None, 'completed'),
                     ('userMessage', 'reply-pending', None), ('agentMessage', None, None)], kinds
    passed('a file change\'s diff arrives on its item before the approval request, which carries none')
    passed('turn/start while an approval is pending joins the turn and leaves the request pending')


def headless(gate, slorp, peer):
    """A session started with no terminal: persistence, client ids, steering, paging, ownership, interrupt."""
    mark = slorp.mark()
    thread, started = start(slorp, gate.work)
    assert started['approvalPolicy'] == 'on-request' and started['sandbox']['type'] == 'readOnly', started
    assert slorp.wait('thread/started', thread, mark)
    rollout = Path(started['thread']['path'])
    assert not rollout.exists()
    assert thread not in [t['id'] for t in slorp.call('thread/list', {'limit': 50})['data']]
    assert 'no rollout found' in peer.call('thread/resume', {'threadId': thread, 'excludeTurns': True})['error']['message']

    mark, turn = run(slorp, thread, 'run sleep 3 ;; say slept', clientUserMessageId='first')
    slorp.wait('item/started', thread, mark, where=lambda f: f['params']['item']['type'] == 'commandExecution')
    steer = slorp.call('turn/start', {'threadId': thread, 'input': text_input('say steered'),
                                      'clientUserMessageId': 'second'})
    assert steer['turn']['id'] == turn, steer
    finish(slorp, thread, mark)
    assert rollout.exists()
    assert thread in [t['id'] for t in slorp.call('thread/list', {'limit': 50})['data']]
    passed('a thread is saved by its first turn and not before')

    fresh = Client(gate.socket, 'fresh')
    whole, = full_turns(fresh, thread)
    prompts = [i for i in whole['items'] if i['type'] == 'userMessage']
    assert [p['clientId'] for p in prompts] == ['first', 'second'], prompts
    assert prompts[0]['startedAtMs'] < prompts[1]['startedAtMs'], prompts
    assert all(i['startedAtMs'] for i in whole['items']), whole
    summary, = fresh.call('thread/turns/list', {'threadId': thread, 'limit': 1})['data']
    assert [(i['type'], i.get('clientId')) for i in summary['items']] == [
        ('userMessage', 'first'), ('agentMessage', None)], summary
    assert summary['itemsView'] == 'summary' and summary['items'][0]['startedAtMs'], summary
    passed('a client message id comes back on its prompt; a prompt that joined a turn is read back with its own '
           'time in the full view and is absent from the summary view')

    page = fresh.call('thread/items/list', {'threadId': thread, 'sortDirection': 'desc', 'limit': 1})
    entry, = page['data']
    assert entry['item']['type'] == 'agentMessage' and entry['turnId'] == turn and entry['startedAtMs'], entry
    older = fresh.call('thread/items/list', {'threadId': thread, 'sortDirection': 'desc', 'limit': 1,
                                             'cursor': page['nextCursor']})
    assert older['data'][0]['item']['id'] != entry['item']['id'], older
    passed('thread/items/list pages newest first, one item at a time, each with its turn and time')
    fresh.close()

    other, _ = start(peer, gate.work)
    assert slorp.call('thread/unsubscribe', {'threadId': other}) == {'status': 'notSubscribed'}
    assert slorp.call('thread/unsubscribe', {'threadId': thread}) == {'status': 'unsubscribed'}
    assert slorp.call('thread/unsubscribe', {'threadId': thread}) == {'status': 'notSubscribed'}
    assert thread in slorp.call('thread/loaded/list', {})['data']
    passed('thread/unsubscribe tells a client whether a thread is one it holds, and changes nothing when it is not')

    mark = slorp.mark()
    peer.call('thread/unsubscribe', {'threadId': other})
    slorp.wait('thread/closed', other, mark, UNLOAD + 5)
    assert 'thread not loaded' in slorp.call('thread/read', {'threadId': other, 'includeTurns': False})['error']['message']
    slorp.wait('thread/closed', thread, mark, UNLOAD + 5)
    assert slorp.call('thread/read', {'threadId': thread, 'includeTurns': False})['thread']['status'] == {
        'type': 'notLoaded'}
    passed('a thread unloads after its last subscriber leaves; one that never ran is gone, one that did reads as '
           'notLoaded')
    return thread


def reload(gate, slorp, peer, thread):
    """Loading a closed thread, and what a second resume looks like to a client making its own."""
    away, mark = slorp.mark(), peer.mark()
    peer.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
    peer.wait('thread/tokenUsage/updated', thread, mark)
    slorp.wait('thread/status/changed', thread, away, where=lambda f: f['params']['status'] == {'type': 'idle'})
    slorp.wait('thread/goal/cleared', thread, away)
    assert not slorp.seen(away, 'thread/started', thread)
    passed('a resume that loads a thread broadcasts a status change and a goal echo, not thread/started, '
           'and replays usage to the client that loaded it')

    def echoes_before_response(prior):
        if prior:
            prior.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
        mark = slorp.mark()
        if prior:
            slorp.call('thread/read', {'threadId': thread, 'includeTurns': False})
            mark = slorp.mark() - 1
            other = Client(gate.socket, 'competitor')
            other.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
        request = slorp.request('thread/resume', {'threadId': thread, 'excludeTurns': True})
        slorp.result(request)
        frames = slorp.frames[mark:]
        answer = next(i for i, f in enumerate(frames) if f.get('id') == request and 'method' not in f)
        count = len([f for f in frames[:answer] if f.get('method', '').startswith('thread/goal/')
                     and thread_of(f) == thread])
        slorp.call('thread/unsubscribe', {'threadId': thread})
        if prior:
            other.close()
        return count

    for _ in range(3):
        assert echoes_before_response(None) == 0
    for _ in range(3):
        assert echoes_before_response(peer) == 1
    passed('a goal echo that precedes a client\'s own resume response is always another client\'s resume')
    peer.call('thread/unsubscribe', {'threadId': thread})


def unattended(gate, slorp, peer):
    """An approval with nobody subscribed: reached with nobody there, and left by the one who was. Then an interrupt."""
    thread, _ = start(slorp, gate.work)
    for before in (True, False):
        prompt = f'escalate touch {gate.root}/unattended ;; say attended'
        mark, _ = run(slorp, thread, ('gate nobody ;; ' if before else '') + prompt)
        if before:
            wait_for(lambda: gate.model.held('nobody'), what='the model to be asked')
        else:
            asked = slorp.wait('item/commandExecution/requestApproval', thread, mark)
        away = peer.mark()
        assert slorp.call('thread/unsubscribe', {'threadId': thread}) == {'status': 'unsubscribed'}
        if before:
            assert not slorp.seen(mark, 'item/commandExecution/requestApproval', thread)
            gate.model.release('nobody')
            peer.wait('thread/status/changed', thread, away, where=lambda f: f['params']['status'] == {
                'type': 'active', 'activeFlags': ['waitingOnApproval']})
        time.sleep(UNLOAD * 2)
        assert not peer.seen(away, 'thread/closed', thread) and not slorp.seen(mark, 'serverRequest/resolved', thread)
        status = peer.call('thread/read', {'threadId': thread, 'includeTurns': False})['thread']['status']
        assert status == {'type': 'active', 'activeFlags': ['waitingOnApproval']}, status
        assert thread in peer.call('thread/loaded/list', {})['data']
        mark = slorp.mark()
        slorp.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
        replayed = slorp.wait('item/commandExecution/requestApproval', thread, mark)
        assert before or replayed['id'] == asked['id'], (replayed, asked)
        slorp.respond(replayed, {'decision': 'decline'})
        done = finish(slorp, thread, mark)
        assert done['status'] == 'completed' and done['items'][-1]['text'] == 'attended', done
        assert not (gate.root/'unattended').exists()
    passed('a turn that reaches an approval after its last subscriber has gone waits for one, stays loaded, and '
           'offers the request to whoever subscribes; so does a request already made when the subscriber leaves')
    slorp.call('thread/unsubscribe', {'threadId': thread})
    peer.call('thread/resume', {'threadId': thread, 'excludeTurns': True})

    mark, turn = run(peer, thread, 'run sleep 30 ;; say never')
    peer.wait('item/started', thread, mark, where=lambda f: f['params']['item']['type'] == 'commandExecution')
    assert peer.call('turn/interrupt', {'threadId': thread, 'turnId': turn}) == {}
    assert finish(peer, thread, mark)['status'] == 'interrupted'
    passed('turn/interrupt ends a running turn as interrupted')
    return thread


def subagents(gate, peer, thread):
    usage = lambda mark, who: [f['params']['tokenUsage']['total']['totalTokens']
                               for f in peer.seen(mark, 'thread/tokenUsage/updated', who)]
    before = peer.mark()
    mark, _ = run(peer, thread, 'say baseline')
    finish(peer, thread, mark)
    base = usage(before, thread)[-1]
    mark, _ = run(peer, thread, 'spawn say child report ;; wait ;; say spawned')
    finish(peer, thread, mark)
    spawn, wait = items(peer, thread, mark, 'collabAgentToolCall')
    child, = spawn['receiverThreadIds']
    assert spawn['tool'] == 'spawnAgent' and spawn['prompt'] == 'say child report', spawn
    assert wait['agentsStates'][child] == {'status': 'completed', 'message': 'child report'}, wait
    report, = items(peer, child, mark, 'agentMessage')
    assert report['text'] == 'child report' and peer.seen(mark, 'turn/completed', child), report
    assert not peer.seen(mark, 'thread/started', child)
    assert usage(mark, child) == [15] and usage(mark, thread)[-1] == base + 45, (usage(mark, child), usage(mark, thread))
    record = peer.call('thread/read', {'threadId': child, 'includeTurns': False})['thread']
    assert record['parentThreadId'] == thread and record['preview'] == 'say child report', record
    assert record['source']['subAgent']['thread_spawn']['depth'] == 1 and record['agentNickname'], record
    assert child in peer.call('thread/loaded/list', {})['data']
    passed('a subagent is a loaded child thread with no thread/started; its events reach the parent\'s subscriber, '
           'its task prompt is on the spawn call, and its usage is not in the parent\'s total')


def compaction(gate, peer, thread):
    mark = peer.mark()
    assert peer.call('thread/compact/start', {'threadId': thread}) == {}
    finish(peer, thread, mark)
    whole, = full_turns(peer, thread)
    assert [i['type'] for i in whole['items']] == ['contextCompaction'], whole
    summary, = peer.call('thread/turns/list', {'threadId': thread, 'limit': 1})['data']
    assert summary['id'] == whole['id'] and summary['items'] == [], summary
    passed('a compaction is a turn of its own, visible in the full view and empty in the summary view')


def goals(gate, slorp, peer, thread):
    goal = peer.call('thread/goal/set', {'threadId': thread, 'objective': 'fixture goal', 'status': 'paused'})['goal']
    mark = peer.mark()
    slorp.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
    echo = peer.wait('thread/goal/updated', thread, mark)
    assert echo['params']['goal'] == goal, echo
    assert slorp.call('thread/unsubscribe', {'threadId': thread}) == {'status': 'unsubscribed'}
    assert peer.call('thread/goal/get', {'threadId': thread})['goal'] == goal
    assert peer.call('thread/goal/clear', {'threadId': thread}) == {'cleared': True}
    passed('subscribing and unsubscribing leave a thread\'s goal exactly as it was')


def streaming(gate, slorp, peer, thread):
    """An answer as it is written: to a subscriber, to one who joins half-way, to one who opted out, and a subagent's.

    Returns what the subscriber received for the thread in the first of its turns, from start to end.
    """
    pieces = Model.pieces(8)
    early, rest = pieces[:4], pieces[4:]
    deltas = lambda client, mark: [f['params'] for f in client.seen(mark, 'item/agentMessage/delta', thread)]
    messages = lambda client, mark, event: items(client, thread, mark, 'agentMessage', event)
    quiet = Client(gate.socket, 'quiet', capabilities={'optOutNotificationMethods': ['item/agentMessage/delta']})
    before = slorp.mark()
    for client in (slorp, quiet):
        client.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
    wait_for(lambda: len(slorp.seen(before, 'thread/goal/cleared', thread)) == 2, what='both goal echoes')
    marks = {client: client.mark() for client in (slorp, quiet, peer)}
    _, turn = run(peer, thread, 'stream 8 half')
    wait_for(lambda: gate.model.held('half'), what='the model to stop half-way')
    wait_for(lambda: len(deltas(slorp, marks[slorp])) == len(early), what='the first half of the answer')
    opened, = messages(slorp, marks[slorp], 'item/started')
    assert (opened['text'], opened['phase']) == ('', 'final_answer'), opened
    assert deltas(slorp, marks[slorp]) == [{'threadId': thread, 'turnId': turn, 'itemId': opened['id'], 'delta': piece}
                                           for piece in early], deltas(slorp, marks[slorp])
    assert not messages(slorp, marks[slorp], 'item/completed')
    received = [f for f in slorp.seen(marks[slorp], thread=thread)
                if f['method'] == 'item/agentMessage/delta' or f['params'].get('item') == opened]
    assert received[0]['method'] == 'item/started', received[0]
    passed('a subscriber that asked for nothing receives an answer as it is written: the message opens empty, '
           'then each piece arrives on its own while the rest is still to come')

    late = Client(gate.socket, 'late')
    marks[late] = late.mark()
    resumed = late.call('thread/resume', {'threadId': thread})
    running = resumed['thread']['turns'][-1]
    assert (running['id'], running['status']) == (turn, 'inProgress'), running
    assert not [i for i in running['items'] if i['type'] == 'agentMessage'], running
    gate.model.release('half')
    for client in (slorp, quiet, peer, late):
        assert finish(client, thread, marks[client])['status'] == 'completed'
    whole, = messages(slorp, marks[slorp], 'item/completed')
    assert (whole['id'], whole['text']) == (opened['id'], ''.join(pieces)), whole
    for client in (slorp, peer):
        assert [d['delta'] for d in deltas(client, marks[client])] == pieces, deltas(client, marks[client])
    passed('the pieces, joined, are the completed message\'s text; the client that started the turn receives '
           'them as well')

    assert deltas(late, marks[late]) == [{'threadId': thread, 'turnId': turn, 'itemId': opened['id'], 'delta': piece}
                                         for piece in rest], deltas(late, marks[late])
    assert not messages(late, marks[late], 'item/started')
    assert messages(late, marks[late], 'item/completed') == [whole]
    passed('a client that subscribes half-way receives only the pieces from then on: what came before is not '
           'replayed, is not in its resume result, and the message is never opened for it; it does receive the '
           'message whole at its end')

    assert not deltas(quiet, marks[quiet])
    assert messages(quiet, marks[quiet], 'item/started') == [opened]
    assert messages(quiet, marks[quiet], 'item/completed') == [whole]
    passed('a client that opts out of item/agentMessage/delta receives none, and still the message\'s start and end')
    for client in (quiet, late):
        client.close()
    turned = slorp.seen(marks[slorp], thread=thread)

    mark = slorp.mark()
    run(peer, thread, 'spawn stream 3 ;; wait ;; say spawned')
    finish(slorp, thread, mark)
    child, = items(slorp, thread, mark, 'collabAgentToolCall')[0]['receiverThreadIds']
    report, = items(slorp, child, mark, 'agentMessage', 'item/started')
    assert [(f['params']['threadId'], f['params']['itemId'], f['params']['delta'])
            for f in slorp.seen(mark, 'item/agentMessage/delta')] == [(child, report['id'], piece)
                                                                      for piece in Model.pieces(3)]
    assert [i['text'] for i in messages(slorp, mark, 'item/started')] == ['spawned']
    passed('a subagent\'s answer reaches the parent\'s subscriber piece by piece under the child\'s thread id; '
           'a message the model sends whole opens with its text and has no pieces')
    slorp.call('thread/unsubscribe', {'threadId': thread})
    return turned[:next(i for i, f in enumerate(turned) if f['method'] == 'turn/completed') + 1]


def large(gate, slorp, peer):
    """Reads bigger than one frame, beside a session whose approval must stay answerable."""
    healthy, _ = start(slorp, gate.work)
    pending, _ = run(slorp, healthy, f'escalate touch {gate.root}/healthy ;; say healthy')
    asked = slorp.wait('item/commandExecution/requestApproval', healthy, pending)

    thread, _ = start(peer, gate.work)
    for _ in range(2):
        mark, _ = run(peer, thread, 'big 9000000')
        finish(peer, thread, mark, 90)
    mark, _ = run(peer, thread, 'run printf "%0200000d" 7 ;; say printed')
    finish(peer, thread, mark)
    command, = items(peer, thread, mark, 'commandExecution')
    assert len(command['aggregatedOutput']) == 200000, len(command['aggregatedOutput'])

    both = slorp.call('thread/turns/list', {'threadId': thread, 'limit': 3, 'sortDirection': 'desc',
                                            'itemsView': 'full'}, 120)['data']
    size = len(json.dumps(both))
    assert size > 16777216 and [len(i['text']) for t in both for i in t['items']
                                if i['type'] == 'agentMessage' and len(i['text']) > 100] == [9000000, 9000000], size
    page = slorp.call('thread/items/list', {'threadId': thread, 'sortDirection': 'desc', 'limit': 2})
    final, kept = (entry['item'] for entry in page['data'])
    assert final['type'] == 'agentMessage' and kept['id'] == command['id'] and page['nextCursor'], page
    assert 60000 < len(kept['aggregatedOutput']) < 70000, len(kept['aggregatedOutput'])
    assert not slorp.closed and not slorp.seen(pending, 'serverRequest/resolved', healthy)
    slorp.respond(asked, {'decision': 'decline'})
    assert finish(slorp, healthy, pending)['items'][-1]['text'] == 'healthy'
    passed('a response larger than 16 MiB arrives whole across fragments; items page in bounded pieces; a command\'s '
           'output is whole on its live event and cut near 64 KiB when read back; an approval waiting on the same '
           'connection is still answerable afterwards')
    for client, target in ((slorp, healthy), (peer, thread)):
        client.call('thread/unsubscribe', {'threadId': target})


def quit_terminal(gate, slorp, terminal, thread):
    mark = slorp.mark()
    terminal.close()
    wait_for(lambda: not terminal.alive(), what='the terminal to exit')
    slorp.quiet(None, thread, mark, 2)
    assert thread in slorp.call('thread/loaded/list', {})['data']
    slorp.call('thread/unsubscribe', {'threadId': thread})
    slorp.wait('thread/closed', thread, mark, UNLOAD + 5)
    passed('a terminal quitting tells other clients nothing; its thread closes once the last subscriber has left')


class Gate:
    def __init__(self, codex, root, env, model, socket):
        self.codex, self.root, self.env, self.model, self.socket = codex, root, env, model, socket
        self.work = root/'work'


def protocol(codex, record, record_stream):
    with workspace() as root:
        env = environment(root)
        version(codex, env)
        model = Model()
        configure(env, model, extra=f'thread_unload_delay_secs = {UNLOAD}')
        Client.recording = [] if record else None
        terminal = None
        try:
            with app_server(codex, root, env) as socket:
                gate = Gate(codex, root, env, model, socket)
                slorp, peer = Client(socket, 'slorp-gate'), Client(socket, 'peer')
                handshake(slorp, peer)
                terminal, session = terminal_session(gate, slorp, peer)
                live_turn(gate, slorp, peer, terminal, session)
                approvals(gate, slorp, peer, terminal, session)
                file_change(gate, slorp, session)
                saved = headless(gate, slorp, peer)
                reload(gate, slorp, peer, saved)
                worked = unattended(gate, slorp, peer)
                subagents(gate, peer, worked)
                compaction(gate, peer, worked)
                goals(gate, slorp, peer, worked)
                streamed = streaming(gate, slorp, peer, worked)
                quit_terminal(gate, slorp, terminal, session)
                recorded, Client.recording = Client.recording, None
                large(gate, slorp, peer)
                if record:
                    save(recorded, root, record)
                if record_stream:
                    save_stream(streamed, root, record_stream)
        except BaseException:
            (root/'model-requests.json').write_text(json.dumps(model.captured()[-5:], indent=1))
            print('=== app server log ===\n' + (root/'app.log').read_text()[-3000:], flush=True)
            raise
        finally:
            Client.recording = None
            if terminal:
                terminal.close()
            model.close()


def launch_policy(codex):
    """Slorp's thread/start beside a terminal's session in the same directory, under each configuration."""
    read_only, workspace_profile = PROFILES['readOnly'], PROFILES['workspaceWrite']
    cases = [
        ('default configuration, directory not trusted', '', False, None, read_only),
        ('default configuration, trusted directory', '', True, None, workspace_profile),
        ('user configuration: never ask, no sandbox', 'approval_policy = "never"\nsandbox_mode = "danger-full-access"',
         False, None, None),
        ('user configuration: workspace-write, directory not trusted',
         'approval_policy = "on-request"\nsandbox_mode = "workspace-write"', False, None, None),
        ('user configuration: read-only, trusted directory', 'sandbox_mode = "read-only"', True, None, None),
        ('project configuration asking for no sandbox, directory not trusted', '', False,
         'approval_policy = "never"\nsandbox_mode = "danger-full-access"\n', read_only),
        ('project configuration asking for no sandbox, trusted directory', '', True,
         'approval_policy = "never"\nsandbox_mode = "danger-full-access"\n', None),
    ]
    for label, extra, trusted, project, profile in cases:
        with workspace() as root:
            env = environment(root)
            model = Model()
            work = root/'work'
            work.mkdir()
            if project:
                (work/'.codex').mkdir()
                (work/'.codex/config.toml').write_text(project)
            configure(env, model, extra=extra, trusted=[work] if trusted else [])
            terminal = None
            try:
                with app_server(codex, root, env) as socket:
                    slorp = Client(socket, 'slorp-gate')
                    mark = slorp.mark()
                    terminal = Terminal([codex, '--remote', f'unix://{socket}'], work, env)
                    thread = slorp.wait('thread/started', since=mark)['params']['thread']['id']
                    terminal.wait('AskCodextodoanything')
                    terminal.enter('say materialized')
                    slorp.wait('thread/status/changed', thread, mark,
                               where=lambda f: f['params']['status'] == {'type': 'idle'})
                    theirs = wait_for(lambda: r if 'thread' in (r := slorp.call(
                        'thread/resume', {'threadId': thread, 'excludeTurns': True})) else None)
                    ours = slorp.call('thread/start', {'cwd': str(work)})
                    mine, other = policy(ours), policy(theirs)
                    named, unnamed = mine.pop('activePermissionProfile'), other.pop('activePermissionProfile')
                    assert mine == other, (label, mine, other)
                    assert unnamed is None and named == profile, (label, named, profile)
                    print(f'  {label}: terminal {policy_text(theirs)}, thread/start {policy_text(ours)}', flush=True)
                    for sandbox in ('', 'read-only', 'workspace-write'):
                        for approvals in ('', 'ask', 'auto-review', 'never'):
                            if not sandbox and not approvals:
                                continue
                            got = slorp.call('thread/start', dict(overrides(sandbox, approvals), cwd=str(work)))
                            assert answers(got, sandbox, approvals), (label, sandbox, approvals, policy(got))
                            if not sandbox:
                                assert got['sandbox'] == theirs['sandbox'], (label, approvals, policy(got))
                            if not approvals:
                                want = (theirs['approvalPolicy'], theirs['approvalsReviewer'])
                                if project and not trusted and sandbox == 'workspace-write':
                                    want = ('never', 'user')
                                assert (got['approvalPolicy'], got['approvalsReviewer']) == want, (
                                    label, sandbox, policy(got))
            except BaseException:
                print(f'=== {label}: app server log ===\n' + (root/'app.log').read_text()[-2000:], flush=True)
                raise
            finally:
                if terminal:
                    terminal.close()
                model.close()
    passed('thread/start with no overrides gets the approval policy, reviewer and whole sandbox of a --remote '
           f'terminal\'s session in the same directory, under {len(cases)} configurations; where the configuration '
           'sets no sandbox it also names the built-in permission profile for the one it got, which the '
           'terminal\'s session never does')
    passed('thread/start with a profile\'s sandbox, approvals or both gets what the profile asked under each of '
           f'the {len(cases)} configurations, a sandbox that configuration sets to none included, and in what the '
           'profile leaves open the terminal\'s session\'s sandbox, or approval policy and reviewer, but for one '
           'case: in a directory not trusted whose project configuration asks for approval policy `never`, which '
           'the terminal\'s session does not take, a profile asking for `workspace-write` alone gets `never`. Slorp '
           'no longer sends a sandbox without approvals, so a session of its own never meets that case; approvals '
           'without a sandbox meet no such exception in any of the configurations')


def resume(client, thread, sandbox, approvals, kept):
    """Reopen a closed thread with a profile's sandbox and approvals, see it answered with them, and keep the
    answer."""
    params = dict(overrides(sandbox, approvals), threadId=thread, excludeTurns=True)
    resumed = client.call('thread/resume', params)
    assert 'thread' in resumed and answers(resumed, sandbox, approvals), (params, resumed)
    kept.append({'shape': f'recv response:thread/resume {sandbox or "-"} {approvals or "-"}', 'asked': params,
                 'message': {'result': resumed}})
    return resumed


def asked_anything(client, thread, mark):
    return [f['method'] for f in client.seen(mark, thread=thread) if f['method'] in ASKED]


def permissions(codex, record):
    """G2 and G3 of the plan's permissions on the profile: what thread/start's sandbox and approvals do to a
    thread's writes in its directory, on its first turn and its second, and what a reopened thread keeps."""
    kept = []
    with workspace() as root:
        env = environment(root)
        version(codex, env)
        model = Model()
        configure(env, model, extra=f'thread_unload_delay_secs = {UNLOAD}')
        work = root/'work'
        try:
            with app_server(codex, root, env) as socket:
                slorp, peer = Client(socket, 'slorp-gate'), Client(socket, 'peer')

                def begin(sandbox, approvals):
                    params = dict(overrides(sandbox, approvals), cwd=str(work))
                    started = slorp.call('thread/start', params)
                    assert 'thread' in started and answers(started, sandbox, approvals), (params, started)
                    kept.append({'shape': f'recv response:thread/start {sandbox or "-"} {approvals or "-"}',
                                 'asked': params, 'message': {'result': started}})
                    return started['thread']['id'], started

                thread, started = begin('workspace-write', 'never')
                for n in (1, 2):
                    mark, _ = run(slorp, thread, f'patch patched{n}.txt ;; run sh -c "echo ran > ran{n}.txt" ;; '
                                                 f'say done{n}')
                    turn = finish(slorp, thread, mark)
                    assert turn['status'] == 'completed' and not asked_anything(slorp, thread, mark), turn
                    assert (work/f'patched{n}.txt').read_text() == 'fixture line\n', n
                    assert (work/f'ran{n}.txt').read_text() == 'ran\n', n
                passed(f'G2: thread/start with sandbox `workspace-write` and approvalPolicy `never`, in a directory '
                       f'Codex does not trust, is answered {json.dumps(policy(started), sort_keys=True)}; on its first turn and on a second turn '
                       f'that names neither, a patch and a shell command each write in the directory with nothing '
                       f'asked')
                again = peer.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
                assert policy(again) == policy(started), (policy(again), policy(started))
                passed('G2: the thread still loaded, another client\'s thread/resume answers with the same approval '
                       'policy, reviewer, sandbox and permission profile')

                other, ro = begin('read-only', 'never')
                mark, _ = run(slorp, other, 'patch refused.txt ;; say after')
                turn = finish(slorp, other, mark)
                assert turn['status'] == 'completed' and not asked_anything(slorp, other, mark), turn
                assert not (work/'refused.txt').exists()
                told = [i['output'] for q in model.captured()[-1:] for i in q['body']['input']
                        if i.get('type') == 'function_call_output']
                passed(f'G2: sandbox `read-only` with approvalPolicy `never` is answered {policy_text(ro)}; a patch in '
                       f'the directory is not written and nothing is asked, the turn going on to its answer; the '
                       f'model was told {str(told[-1:])[:200]}')

                asking, ask = begin('read-only', 'ask')
                mark, _ = run(slorp, asking, 'patch asked.txt ;; say after')
                request = slorp.wait('item/fileChange/requestApproval', asking, mark)
                assert not (work/'asked.txt').exists()
                slorp.respond(request, {'decision': 'decline'})
                finish(slorp, asking, mark)
                passed(f'G2: sandbox `read-only` with approvalPolicy `on-request` and reviewer `user` is answered '
                       f'{policy_text(ask)}, reviewer {ask["approvalsReviewer"]!r}, and a patch asks the user')

                for sandbox in ('read-only', 'workspace-write'):
                    review, reviewed = begin(sandbox, 'auto-review')
                    print(f'  auto-review with {sandbox}: {json.dumps(policy(reviewed), sort_keys=True)}', flush=True)
                passed('G2: approvalPolicy `on-request` with approvalsReviewer `auto_review` is taken and answered as '
                       'asked, under either sandbox; whether the reviewer decides anything is not shown here')

                for n in (1, 2):
                    for sandbox in ('', 'read-only', 'workspace-write'):
                        for approvals in ('', 'ask', 'auto-review', 'never'):
                            begin(sandbox, approvals)
                passed('G2: every combination of a sandbox and approvals is answered as asked, a sandbox alone included, '
                       'which Slorp no longer sends')

                # G3: closed, as Slorp's Stop leaves it, and reopened as Slorp's Reopen does.
                mark, _ = run(slorp, review, 'say reviewed')
                finish(slorp, review, mark)
                mark = slorp.mark()
                for client in (slorp, peer):
                    client.call('thread/unsubscribe', {'threadId': thread})
                slorp.call('thread/unsubscribe', {'threadId': review})
                slorp.wait('thread/closed', thread, mark, UNLOAD + 5)
                slorp.wait('thread/closed', review, mark, UNLOAD + 5)
                fresh = Client(socket, 'fresh')
                reopened = fresh.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
                kept.append({'shape': 'recv response:thread/resume - -', 'asked': {},
                             'message': {'result': reopened}})
                mark, _ = run(fresh, thread, 'patch reopened.txt ;; say reopened')
                asked = fresh.wait(None, thread, mark, where=lambda f: f['method'] in ASKED + ('turn/completed',))
                if asked['method'] in ASKED:
                    fresh.respond(asked, {'decision': 'decline'})
                    finish(fresh, thread, mark)
                kept_policy = (reopened['approvalPolicy'], reopened['approvalsReviewer'], reopened['sandbox']['type'])
                assert kept_policy == ('never', 'user', 'readOnly'), policy(reopened)
                assert asked['method'] == 'turn/completed' and not (work/'reopened.txt').exists(), asked
                passed(f'G3: a thread started with `workspace-write` and `never`, closed and reopened by thread/resume '
                       f'with no overrides on the same app server, as Slorp\'s Reopen does, keeps approval policy '
                       f'`never` and loses its sandbox to the configuration\'s: '
                       f'{json.dumps(policy(reopened), sort_keys=True)}; a patch then asks nothing and is not written')
                reviewed = fresh.call('thread/resume', {'threadId': review, 'excludeTurns': True})
                assert (reviewed['approvalPolicy'], reviewed['approvalsReviewer'], reviewed['sandbox']['type']) == (
                    'on-request', 'auto_review', 'readOnly'), policy(reviewed)
                passed('G3: one started with `workspace-write` and auto-review, reopened likewise, keeps approval policy '
                       '`on-request` and reviewer `auto_review` and loses its sandbox to the configuration\'s `readOnly`')

                # Reopened again, now saying what each was started with.
                mark = fresh.mark()
                for closing in (thread, review):
                    fresh.call('thread/unsubscribe', {'threadId': closing})
                    fresh.wait('thread/closed', closing, mark, UNLOAD + 5)
                again = Client(socket, 'again')
                resumed = resume(again, thread, 'workspace-write', 'never', kept)
                for n in (1, 2):
                    mark, _ = run(again, thread, f'patch resumed{n}.txt ;; say resumed{n}')
                    turn = finish(again, thread, mark)
                    assert turn['status'] == 'completed' and not asked_anything(again, thread, mark), turn
                    assert (work/f'resumed{n}.txt').read_text() == 'fixture line\n', n
                resume(again, review, 'workspace-write', 'auto-review', kept)
                passed(f'G3: thread/resume takes sandbox, approvalPolicy and approvalsReviewer as thread/start does: a '
                       f'closed thread reopened with `workspace-write` and `never` is answered '
                       f'{json.dumps(policy(resumed), sort_keys=True)}, and on two turns a patch writes in the '
                       f'directory with nothing asked, as on a fresh start; one reopened with `workspace-write` and '
                       f'auto-review is answered with both')
                again.close()
                fresh.close()
                slorp.close()
                peer.close()
            with app_server(codex, root, env, name='second') as socket:
                fresh = Client(socket, 'fresh')
                mark = fresh.mark()
                reopened = fresh.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
                assert (reopened['approvalPolicy'], reopened['sandbox']['type']) == ('never', 'readOnly'), reopened
                passed(f'G3: on a new app server likewise: {json.dumps(policy(reopened), sort_keys=True)}')
                fresh.call('thread/unsubscribe', {'threadId': thread})
                fresh.wait('thread/closed', thread, mark, UNLOAD + 5)
                again = Client(socket, 'again')
                resume(again, thread, 'read-only', 'ask', kept)
                mark, _ = run(again, thread, 'patch narrowed.txt ;; say narrowed')
                request = again.wait('item/fileChange/requestApproval', thread, mark)
                assert not (work/'narrowed.txt').exists()
                again.respond(request, {'decision': 'decline'})
                finish(again, thread, mark)
                passed('G3: on a new app server, the same thread reopened with `read-only` and `ask` is answered with '
                       'them, and a patch asks the user: what thread/resume is sent decides, narrower as well as wider')
                again.close()
                fresh.close()
        except BaseException:
            (root/'model-requests.json').write_text(json.dumps(model.captured()[-5:], indent=1))
            print('=== app server log ===\n' + (root/'app.log').read_text()[-3000:], flush=True)
            raise
        finally:
            model.close()
        if record:
            passed(f'recorded {write(kept, root, record)} answers to {record}')


def shape_of(message):
    return message['method'] + ':' + str(((message.get('params') or {}).get('item') or {}).get('type', ''))


def save(recorded, root, target):
    """Write a few frames of every shape seen, with this machine's details replaced."""
    kept, counts = [], {}
    names = {}
    for entry in recorded:
        message = entry['message']
        if entry['direction'] == 'send' and 'method' in message and 'id' in message:
            names[(entry['client'], message['id'])] = message['method']
        if 'method' in message:
            shape = shape_of(message)
        elif entry['direction'] == 'send':
            shape = 'response:server-request'
        else:
            shape = 'response:' + names[(entry['client'], message['id'])] + (':error' if 'error' in message else '')
        shape = entry['direction'] + ' ' + shape
        counts[shape] = counts.get(shape, 0) + 1
        if counts[shape] <= 2:
            kept.append({'shape': shape, 'message': message})
    lines = write(kept, root, target)
    passed(f'recorded {lines} frames of {len(counts)} shapes to {target}')


def save_stream(frames, root, target):
    """Write every frame of one streamed turn as its subscriber received them, in order, details replaced."""
    lines = write([{'shape': 'recv ' + shape_of(frame), 'message': frame} for frame in frames], root, target)
    passed(f'recorded the {lines} frames of a streamed turn to {target}')


def write(kept, root, target):
    """Write frames one to a line with this machine's details replaced, and return how many."""
    home = os.path.realpath(root)
    text = '\n'.join(json.dumps(entry, sort_keys=True) for entry in kept) + '\n'
    for private, public in ((home, '/gate'), (home.removeprefix('/private'), '/gate')):
        text = text.replace(private, public)
    lines = []
    for line in text.splitlines():
        entry = json.loads(line)
        scrub(entry['message'])
        lines.append(json.dumps(entry, sort_keys=True))
    Path(target).parent.mkdir(parents=True, exist_ok=True)
    Path(target).write_text('\n'.join(lines) + '\n')
    return len(lines)


def scrub(value):
    """Replace host, installation and platform details in place."""
    if isinstance(value, dict):
        for key, inner in value.items():
            if key in ('serverName', 'installationId') and isinstance(inner, str):
                value[key] = 'fixture'
            elif key == 'userAgent' and isinstance(inner, str):
                value[key] = inner.split(' ', 1)[0] + ' (fixture) fixture (' + inner.rsplit('(', 1)[-1]
            elif key in ('instructions', 'baseInstructions', 'developerInstructions') and isinstance(inner, str):
                value[key] = inner[:80]
            else:
                scrub(inner)
    elif isinstance(value, list):
        for inner in value:
            scrub(inner)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--record', metavar='PATH', help='write representative frames, scrubbed, to PATH')
    parser.add_argument('--record-stream', metavar='PATH',
                        help='write every frame of one streamed turn, scrubbed, to PATH')
    parser.add_argument('--record-permissions', metavar='PATH',
                        help='write the answers to thread/start of each sandbox and approvals, scrubbed, to PATH')
    parser.add_argument('--only', choices=('protocol', 'policy', 'permissions'), help='run one part of the gate')
    args = parser.parse_args()
    codex = shutil.which('codex')
    assert codex, 'codex is not on PATH'
    if args.only in (None, 'protocol'):
        protocol(codex, args.record, args.record_stream)
    if args.only in (None, 'policy'):
        launch_policy(codex)
    if args.only in (None, 'permissions'):
        permissions(codex, args.record_permissions)


if __name__ == '__main__':
    main()
