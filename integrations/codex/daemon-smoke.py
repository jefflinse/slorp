"""Codex 0.173.0 managed-daemon smoke: what a private app server cannot show.

A plain `codex` terminal starts the shared daemon of an isolated Codex home,
and a second client stands where Slorp will. The daemon is stopped and
restarted, so it must be one of this gate's own: the real Codex home is never
used, and the gate checks that it was left alone.
"""

import argparse
import os
from pathlib import Path
import shutil
import subprocess
import time

from fixture import (Client, Model, NotOurs, Terminal, configure, daemon_sockets, environment, installed_under,
                     own_endpoint, policy, processes, real_control, version, wait_for, workspace)


UNLOAD = 3
# How long Slorp waits after the socket appears before it connects, so the terminal that started the daemon
# names it. A client that connects at once wins that race: the terminal's own handshake lands about 0.2s later.
SETTLE = 5


def passed(text):
    print('PASS:', text, flush=True)


def text_input(text):
    return [{'type': 'text', 'text': text}]


def squeezed(text):
    return ''.join(text.split())


class Deliberate(Exception):
    """The failure --self-test raises to see what a failed run leaves behind."""


def real_home():
    """What exists and runs for the real Codex home, to compare before and after."""
    control = real_control().parent
    entries = []
    for entry in (sorted(control.iterdir()) if control.is_dir() else []):
        status = entry.lstat()
        target = os.readlink(entry) if entry.is_symlink() else None
        there = os.stat(target).st_ino if target and os.path.exists(target) else None
        entries.append((entry.name, status.st_ino, target, there))
    return entries, sorted(installed_under(control.parent/'packages'))


def daemon(codex, root, env, command):
    """Run a daemon command against the isolated home, having first shown that its daemon is this run's own."""
    if not own_endpoint(root) and command != 'start':
        raise NotOurs(f'no daemon of this run to {command}')
    result = subprocess.run([codex, 'app-server', 'daemon', command], env=env, capture_output=True, text=True,
                            timeout=120)
    assert result.returncode == 0, result.stderr
    return result.stdout.strip().splitlines()[-1]


def ready(terminal):
    terminal.wait('Ask Codex to do anything', seconds=60)


def terminal_first(codex, root, env, work, socket, fail):
    terminal = Terminal([codex], work, env)
    wait_for(socket.exists, 60, 'the terminal to start its daemon')
    if not own_endpoint(root):
        raise NotOurs('the terminal\'s daemon socket is not where this run\'s home points')
    time.sleep(SETTLE)
    ready(terminal)
    if fail:
        raise Deliberate
    slorp = Client(str(socket), 'slorp-gate')
    assert slorp.hello['userAgent'].startswith('codex-tui/0.173.0 '), slorp.hello
    thread, = slorp.call('thread/loaded/list', {})['data']
    record = slorp.call('thread/read', {'threadId': thread, 'includeTurns': False})['thread']
    assert record['originator'] == 'codex-tui' and record['cwd'] == str(work), record
    passed('a plain terminal starts the daemon, names it, and its session is listed to a second client')

    mark, screen = slorp.mark(), terminal.mark()
    slorp.call('turn/start', {'threadId': thread, 'input': text_input('say reply from the page')})
    wait_for(lambda: 'replyfromthepage' in squeezed(terminal.text(screen)).replace('sayreplyfromthepage', ''),
             what='the answer on the terminal')
    slorp.wait('thread/status/changed', thread, mark, where=lambda f: f['params']['status'] == {'type': 'idle'})
    passed('a prompt from the second client runs in the terminal\'s session')

    theirs = wait_for(lambda: r if 'thread' in (r := slorp.call(
        'thread/resume', {'threadId': thread, 'excludeTurns': True})) else None)
    ours = slorp.call('thread/start', {'cwd': str(work)})
    assert set(theirs['approvalPolicy']) == {'granular'} and theirs['sandbox']['type'] == 'workspaceWrite', theirs
    assert theirs['approvalsReviewer'] == 'user', theirs
    assert ours['approvalPolicy'] == 'on-request' and ours['approvalsReviewer'] == 'user', ours
    assert ours['sandbox'] == {'type': 'readOnly', 'networkAccess': False}, ours
    mine, mark = ours['thread']['id'], slorp.mark()
    slorp.call('turn/start', {'threadId': mine, 'input': text_input(f'run touch {work}/unasked ;; say tried')})
    done = slorp.wait('turn/completed', mine, mark)['params']['turn']
    assert done['items'][-1]['text'] == 'tried' and not (work/'unasked').exists(), done
    assert not slorp.seen(mark, 'item/commandExecution/requestApproval', mine)
    released = slorp.mark()
    assert slorp.call('thread/unsubscribe', {'threadId': mine}) == {'status': 'unsubscribed'}
    passed('a plain terminal starts with granular approval reviewed by the user and workspace-write. '
           'thread/start with no overrides uses read-only with no network and approvals reviewed by the user. '
           'The attempted write fails without an approval request')

    mark = slorp.mark()
    assert slorp.call('thread/unsubscribe', {'threadId': thread}) == {'status': 'unsubscribed'}
    time.sleep(UNLOAD * 2 + 1)
    assert thread in slorp.call('thread/loaded/list', {})['data']
    assert not slorp.seen(mark, 'thread/closed', thread)
    terminal.close()
    wait_for(lambda: not terminal.alive(), what='the terminal to exit')
    slorp.wait('thread/closed', thread, mark, UNLOAD + 5)
    passed('an idle terminal keeps a thread loaded after the other client lets go; '
           'it unloads once the terminal has quit, with no notice of the quit itself')

    slorp.wait('thread/closed', mine, released, UNLOAD + 5)
    for thread_id, original in ((mine, ours), (thread, theirs)):
        reopened = slorp.call('thread/resume', {'threadId': thread_id, 'excludeTurns': True})
        assert reopened['thread']['id'] == thread_id and reopened['thread']['cwd'] == str(work), reopened
        assert reopened['approvalPolicy'] == original['approvalPolicy'], policy(reopened)
        assert reopened['approvalsReviewer'] == original['approvalsReviewer'], policy(reopened)
        assert reopened['sandbox'] == original['sandbox'], (policy(original), policy(reopened))
        assert slorp.call('thread/unsubscribe', {'threadId': thread_id}) == {'status': 'unsubscribed'}
    passed('Reopen with no overrides keeps each closed session\'s effective approval policy, reviewer and whole sandbox '
           'under the fixture configuration')
    return slorp


def attach(codex, env, work, slorp):
    thread = slorp.call('thread/start', {'cwd': str(work)})['thread']['id']
    mark = slorp.mark()
    turn = slorp.call('turn/start', {'threadId': thread, 'input': text_input('run sleep 8 ;; say slept through it')})
    slorp.wait('item/started', thread, mark, where=lambda f: f['params']['item']['type'] == 'commandExecution')
    seen = slorp.mark()
    terminal = Terminal([codex, 'resume', thread], work, env)
    slorp.wait('thread/goal/cleared', thread, seen, 30)
    assert not slorp.seen(mark, 'turn/completed', thread), 'the turn ended before the terminal attached'
    done = slorp.wait('turn/completed', thread, mark, 30)['params']['turn']
    assert done['id'] == turn['turn']['id'] and done['status'] == 'completed', done
    terminal.wait('slept through it', seconds=20)
    screen = terminal.mark()
    slorp.call('turn/start', {'threadId': thread, 'input': text_input('say second from the page')})
    wait_for(lambda: 'secondfromthepage' in squeezed(terminal.text(screen)).replace('saysecondfromthepage', ''),
             what='the second answer on the terminal')
    passed('plain `codex resume <id>` attaches to a turn a headless client started and is still running, '
           'and the attach shows to that client as a goal echo')
    return terminal, thread


def stopped(codex, root, env, socket, slorp, terminal):
    daemon(codex, root, env, 'stop')
    wait_for(lambda: slorp.closed, 15, 'the client\'s connection to close')
    assert not socket.exists() and not socket.is_symlink()
    terminal.wait('Reconnecting to server', seconds=20)
    assert terminal.alive()
    terminal.close()
    wait_for(lambda: not terminal.alive(), what='the terminal to exit')
    passed(f'stopping the daemon ends a client\'s connection ({slorp.closed}) and removes the socket; '
           'a terminal stays up, trying to reconnect')


def slorp_first(codex, root, env, work, socket, saved):
    assert '"status":"started"' in daemon(codex, root, env, 'start')
    assert '"status":"running"' in daemon(codex, root, env, 'version')
    slorp = Client(str(socket), 'slorp-gate')
    assert slorp.hello['userAgent'].startswith('slorp-gate/0.173.0 '), slorp.hello
    assert slorp.call('thread/loaded/list', {})['data'] == []
    assert slorp.call('thread/read', {'threadId': saved, 'includeTurns': False})['thread']['status'] == {
        'type': 'notLoaded'}
    passed('`daemon start` and `daemon version` are not clients; a replacement daemon has the same socket path, '
           'nothing loaded, and yesterday\'s threads only on disk')

    mark = slorp.mark()
    terminal = Terminal([codex], work, env)
    started = slorp.wait('thread/started', since=mark, seconds=60)['params']['thread']
    ready(terminal)
    record = slorp.call('thread/read', {'threadId': started['id'], 'includeTurns': False})['thread']
    assert record['originator'] == 'slorp-gate', record
    other = Client(str(socket), 'another')
    assert other.hello['userAgent'].startswith('slorp-gate/0.173.0 '), other.hello
    other.close()
    passed('a client that reaches a fresh daemon first names it: a terminal opened afterwards has its session '
           'recorded under that client\'s name')

    daemon(codex, root, env, 'restart')
    wait_for(lambda: slorp.closed, 15, 'the client\'s connection to close on restart')
    again = wait_for(lambda: Client(str(socket), 'slorp-gate'), 30, 'the restarted daemon to accept a client')
    assert again.call('thread/loaded/list', {})['data'] is not None
    again.close()
    terminal.close()
    passed('restarting the daemon ends a client\'s connection and the same socket path accepts it again')


def smoke(codex, fail=False, seen=None):
    with workspace() as root:
        env = environment(root)
        version(codex, env)
        model = Model()
        work = root/'work'
        work.mkdir()
        configure(env, model, extra=f'thread_unload_delay_secs = {UNLOAD}')
        socket = Path(env['CODEX_HOME'])/'app-server-control/app-server-control.sock'
        try:
            slorp = terminal_first(codex, root, env, work, socket, fail)
            terminal, saved = attach(codex, env, work, slorp)
            stopped(codex, root, env, socket, slorp, terminal)
            slorp_first(codex, root, env, work, socket, saved)
        finally:
            if seen is not None:
                seen.update(root=root, terminals=[t.pid for t in Terminal.spawned], endpoint=own_endpoint(root),
                            daemon=installed_under(root))
            model.close()


def self_test(codex):
    """Fail on purpose just after a terminal is up, and check that nothing of the run outlives it."""
    seen = {}
    try:
        smoke(codex, fail=True, seen=seen)
    except Deliberate:
        pass
    else:
        raise AssertionError('the deliberate failure did not happen')
    assert seen['terminals'] and seen['endpoint'] and seen['daemon'], seen
    alive = set(processes())
    assert not alive & (set(seen['terminals']) | seen['daemon']), 'a terminal or daemon outlived a failed run'
    assert not installed_under(seen['root'])
    assert not seen['endpoint'].exists() and str(seen['endpoint']) not in daemon_sockets()
    assert not seen['root'].exists()
    passed('a run that fails with a terminal up leaves no terminal, no daemon, no socket and no files')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--self-test', action='store_true', help='check that a failed run cleans up after itself')
    args = parser.parse_args()
    codex = shutil.which('codex')
    assert codex, 'codex is not on PATH'
    before = real_home()
    if args.self_test:
        self_test(codex)
    else:
        smoke(codex)
    assert real_home() == before, (before, real_home())
    passed('the real Codex home\'s daemon, socket and processes were not touched')


if __name__ == '__main__':
    main()
