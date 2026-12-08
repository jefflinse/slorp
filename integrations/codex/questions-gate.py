"""Check Plan-mode questions on the pinned Codex CLI with a plain terminal.

The terminal and the second app-server client share a daemon in an isolated
home. A loopback model records the exact answers it receives from both clients.
"""

import json
from pathlib import Path
import shutil

from fixture import Client, Model, Terminal, configure, environment, own_endpoint, version, wait_for, workspace


METHOD = 'item/tool/requestUserInput'
OTHER = 'None of the above'
QUESTIONS = [
    {'id': 'pace', 'header': 'Pace', 'question': 'Which pace works?',
     'options': [{'label': 'Slow', 'description': 'Take it in stages.'},
                 {'label': 'Fast, with review', 'description': 'Keep the review.'}]},
    {'id': 'name', 'header': 'Name', 'question': 'What name works?',
     'options': [{'label': 'Maple', 'description': 'The first name.'},
                 {'label': 'Cedar', 'description': 'The second name.'}]},
]


def ask(terminal, client, thread, last_words):
    since, screen = client.mark(), terminal.mark()
    terminal.enter(f'ask {json.dumps(QUESTIONS)} ;; say {last_words}')
    request = client.wait(METHOD, thread, since)
    terminal.wait(f'3. {OTHER}', screen)
    params = request['params']
    assert params['isBlocking'] is True and params['autoResolutionMs'] is None, params
    assert params['questions'] == [dict(q, isOther=True, isSecret=False) for q in QUESTIONS], params
    status = client.call('thread/read', {'threadId': thread})['thread']['status']
    assert status == {'type': 'active', 'activeFlags': ['waitingOnUserInput']}, status
    return request


def answer(**by_id):
    return {'answers': {key: {'answers': values} for key, values in by_id.items()}}


def resolved(client, request, since):
    thread = request['params']['threadId']
    return client.wait('serverRequest/resolved', thread, since,
                       where=lambda f: f['params']['requestId'] == request['id'])


def finished(terminal, client, model, request, since, screen, captured, last_words, expected):
    params = request['params']
    thread, turn_id, call_id = params['threadId'], params['turnId'], params['itemId']
    turn = client.wait('turn/completed', thread, since, where=lambda f: f['params']['turn']['id'] == turn_id)
    turn = turn['params']['turn']
    assert turn['status'] == 'completed' and [item['text'] for item in turn['items']] == [last_words], turn
    terminal.wait(f'• {last_words}', screen)
    outputs = [json.loads(i['output']) for r in model.captured()[captured:] if r['method'] == 'POST'
               for i in r['body'].get('input', []) if i.get('type') == 'function_call_output' and i['call_id'] == call_id]
    assert outputs == [expected], outputs
    assert client.seen(since, METHOD, thread) == [request]
    status = client.call('thread/read', {'threadId': thread})['thread']['status']
    assert status == {'type': 'idle'}, status


def terminal_answer(terminal):
    """Pick Other, add a note, and answer the second question by its first choice."""
    screen = terminal.mark()
    terminal.type('3\x1b[D\t')  # Selecting 3 advances. Left returns to that question and Tab opens its note.
    terminal.wait('esc to clear notes', screen)
    terminal.enter('In stages, then review.')
    terminal.enter()


def gate(codex):
    with workspace() as root:
        env = environment(root)
        print(version(codex, env), flush=True)
        work = root/'work'
        work.mkdir()
        model = Model()
        terminal, client, fresh, pending = None, None, None, None
        try:
            configure(env, model, trusted=[work])
            control = Path(env['CODEX_HOME'])/'app-server-control/app-server-control.sock'
            terminal = Terminal([codex], work, env)
            wait_for(control.exists, 60, 'the terminal to start its daemon')
            assert own_endpoint(root), 'the daemon socket is not this run’s'
            terminal.wait('Ask Codex to do anything', seconds=60)
            terminal.enter('say warmup complete')
            terminal.wait('Worked for')
            screen = terminal.mark()
            terminal.enter('/plan')
            terminal.wait('for Plan mode.', screen)
            client = Client(str(control), 'question-gate')
            assert client.hello['userAgent'].startswith('codex-tui/0.173.0 '), client.hello
            thread, = [t for t in client.call('thread/loaded/list', {})['data']
                       if client.call('thread/read', {'threadId': t})['thread']['threadSource'] == 'user']
            resumed = client.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
            assert resumed['collaborationMode']['mode'] == 'plan', resumed['collaborationMode']['mode']

            last_words = 'peer advanced the turn'
            captured = len(model.captured())
            original = ask(terminal, client, thread, last_words)
            client.close()
            fresh = Client(str(control), 'question-gate-reconnected')
            since = fresh.mark()
            fresh.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
            pending = fresh.wait(METHOD, thread, since)
            assert (pending['id'], pending['params']) == (original['id'], original['params']), pending
            screen = terminal.mark()
            expected = answer(pace=['Fast, with review', 'user_note: Save the checklist.'], name=['Cedar'])
            fresh.respond(pending, expected)
            resolved(fresh, pending, since)
            finished(terminal, fresh, model, pending, since, screen, captured, last_words, expected)
            print('PASS: reconnect replays the same question. One peer reply clears the terminal form and '
                  'the model receives both choices and the note.', flush=True)

            last_words = 'terminal advanced the turn'
            captured, since = len(model.captured()), fresh.mark()
            pending = ask(terminal, fresh, thread, last_words)
            screen = terminal.mark()
            terminal_answer(terminal)
            resolved(fresh, pending, since)
            fresh.respond(pending, answer(pace=['Slow'], name=['Cedar']))
            expected = answer(pace=[OTHER, 'user_note: In stages, then review.'], name=['Maple'])
            finished(terminal, fresh, model, pending, since, screen, captured, last_words, expected)
            print('PASS: a terminal answer clears the peer request. The model receives the terminal’s choices '
                  'and free text once, even if the peer sends another reply.', flush=True)
        except BaseException:
            if terminal is not None:
                print('Terminal tail:\n' + terminal.text()[-4000:], flush=True)
            if fresh is not None and pending is not None:
                # A daemon with a blocked turn can wait for the turn during shutdown.
                params = pending['params']
                try:
                    fresh.call('turn/interrupt', {key: params[key] for key in ('threadId', 'turnId')}, seconds=3)
                except (OSError, AssertionError):
                    pass  # workspace() still owns cleanup if the client has gone away.
            raise
        finally:
            if fresh is not None:
                fresh.close()
            if client is not None:
                client.close()
            model.close()


if __name__ == '__main__':
    executable = shutil.which('codex')
    assert executable, 'codex is not on PATH'
    gate(executable)
