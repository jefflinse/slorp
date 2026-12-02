"""Checks of the gates' own fixture: what its cleanup refuses to touch, and how it fails. Needs no Codex."""

import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import threading
import time

import fixture
from fixture import Client, Closed, CleanupFailed, NotOurs, Terminal, own_endpoint, sweep, wait_for, workspace


def passed(text):
    print('PASS:', text, flush=True)


def bound(path):
    """A Unix socket bound at path, as a daemon's is."""
    made = socket.socket(socket.AF_UNIX)
    made.bind(str(path))
    return made


class Stand:
    """A directory of this check's own in place of the per-user daemon directory, and no Codex to call."""

    def __init__(self, stop=None):
        self.stop, self.calls = stop, []

    def __enter__(self):
        self.directory = Path(tempfile.mkdtemp(prefix='codex-daemon-check-', dir='/tmp')).resolve()
        self.saved = fixture.DIRECTORIES, fixture.run_command, fixture.codex_path
        fixture.DIRECTORIES = {self.directory}
        fixture.codex_path = lambda: '/nonexistent/codex'
        fixture.run_command = self.run
        return self

    def run(self, argv, **options):
        self.calls.append(argv)
        if self.stop:
            raise self.stop
        return subprocess.CompletedProcess(argv, 0, b'', b'')

    def __exit__(self, *failure):
        fixture.DIRECTORIES, fixture.run_command, fixture.codex_path = self.saved
        shutil.rmtree(self.directory, ignore_errors=True)


def point(root, target):
    control = root/'home/.codex/app-server-control'
    control.mkdir(parents=True, exist_ok=True)
    link = control/'app-server-control.sock'
    link.unlink(missing_ok=True)
    link.symlink_to(target)


def refused(root, target, why):
    point(root, target)
    try:
        own_endpoint(root)
    except NotOurs as refusal:
        assert why in str(refusal), refusal
    else:
        raise AssertionError(f'{target} was taken for this run\'s own')
    notes, problems = sweep(root)
    assert any('left the daemon socket alone' in note for note in notes) and not problems, (notes, problems)


def ownership():
    elsewhere = Path(tempfile.mkdtemp(prefix='slorp-check-elsewhere-', dir='/tmp')).resolve()
    with Stand() as stand:
        directory = stand.directory
        old = bound(directory/'endpoint')
        other = bound(elsewhere/'endpoint')
        kept = {directory/'endpoint.lock': 'lock', directory/'fresh.lock': 'older lock', elsewhere/'file': 'file'}
        for path, text in kept.items():
            path.write_text(text)
        untouched = lambda: (all(path.read_text() == text for path, text in kept.items())
                             and (directory/'endpoint').is_socket() and (elsewhere/'endpoint').is_socket())
        try:
            with workspace() as root:
                alias = root/'alias'
                alias.symlink_to(directory)
                for spelling in (Path('/tmp')/directory.name/'endpoint', alias/'endpoint',
                                 Path('../../../alias/endpoint')):
                    refused(root, spelling, 'was there before this run')
                    assert untouched()
                refused(root, elsewhere/'file', 'not in a daemon directory this gate inspected')
                refused(root, elsewhere/'endpoint', 'not in a daemon directory this gate inspected')
                (directory/'plain').write_text('a file, not a socket')
                refused(root, directory/'plain', 'is not a socket')
                assert untouched() and (directory/'plain').read_text() == 'a file, not a socket'
                passed('cleanup refuses a socket that was there before the run however its path is spelled, '
                       'anything outside the daemon directory it inspected, and anything that is not a socket')

                fresh = bound(directory/'fresh')
                point(root, alias/'fresh')
                assert own_endpoint(root) == directory/'fresh'
                notes, problems = sweep(root)
                assert not (directory/'fresh').exists() and untouched() and not problems, (notes, problems)
                assert any('fresh.lock alone' in note for note in notes), notes
                assert stand.calls and stand.calls[-1][-2:] == ['daemon', 'stop'], stand.calls
                fresh.close()
                passed('cleanup removes a socket the run made and verified, through the run\'s own home, and '
                       'leaves a lock beside it that was there first')

                first = bound(directory/'swapped')
                point(root, directory/'swapped')
                assert own_endpoint(root) == directory/'swapped'
                first.close()
                (directory/'swapped').unlink()
                second = bound(directory/'swapped')
                point(root, directory/'elsewhere')
                notes, problems = sweep(root)
                assert (directory/'swapped').is_socket() and not problems, (notes, problems)
                assert any('not the file this run verified' in note for note in notes), notes
                second.close()
                (directory/'swapped').unlink()
                passed('a socket replaced after it was verified is left alone')
        finally:
            old.close()
            other.close()
            shutil.rmtree(elsewhere, ignore_errors=True)


def stop_timeout():
    for keep in (False, True):
        with Stand(stop=subprocess.TimeoutExpired(['codex', 'app-server', 'daemon', 'stop'], 60)) as stand:
            before = stand.directory/'before'
            before.write_text('here first')
            os.environ.pop('SLORP_SMOKE_KEEP', None)
            if keep:
                os.environ['SLORP_SMOKE_KEEP'] = '1'
            try:
                with workspace() as root:
                    made = bound(stand.directory/'ours')
                    point(root, stand.directory/'ours')
                    assert own_endpoint(root)
                    before.write_text('changed while the run was going')
            except CleanupFailed as failure:
                text = str(failure)
            else:
                raise AssertionError('a hung daemon stop went unreported')
            finally:
                os.environ.pop('SLORP_SMOKE_KEEP', None)
            made.close()
            assert 'TimeoutExpired' in text and 'daemon' in text, text
            assert not (stand.directory/'ours').exists(), 'the fallback did not remove the run\'s socket'
            assert 'have changed' in text and str(before) in text, text
            assert root.exists() == keep, (root, keep)
            shutil.rmtree(root, ignore_errors=True)
    passed('a daemon stop that hangs is reported, and the rest of cleanup still runs: the run\'s socket is '
           'removed, what was there before is compared, and the workspace is kept or removed as asked')


def terminal_launch():
    with workspace() as root:
        for argv, cwd in ((['/nonexistent/terminal'], root), (['/bin/sleep', '30'], root/'no-such-directory')):
            started = time.time()
            terminal = Terminal(argv, cwd, dict(os.environ))
            wait_for(lambda: not terminal.alive(), 5, 'the failed child to exit')
            assert terminal.status == 127 and time.time() - started < 5, terminal.status
            assert root.exists(), 'the child ran the parent\'s teardown'
        assert len(Terminal.spawned) == 2
    assert not root.exists() and not Terminal.spawned
    passed('a terminal that cannot start exits at once in the child; teardown runs once, in the parent')


def double_close():
    with workspace():
        terminal = Terminal(['/bin/sleep', '30'], '/', dict(os.environ))
        descriptor, closes, real = terminal.fd, [], os.close
        os.close = lambda number: (closes.append(number), real(number))[1]
        try:
            for _ in range(3):
                terminal.close()
        finally:
            os.close = real
        assert closes.count(descriptor) == 1 and terminal.fd is None and not terminal.alive(), closes
    passed('closing a terminal three times closes its descriptor once')


def handshake():
    with workspace() as root:
        for name, behave in (('partial', lambda peer: (peer.recv(4096), peer.sendall(b'HTTP/1.1 101 Switching'),
                                                       peer.close())),
                             ('abrupt', lambda peer: peer.close()),
                             ('silent', lambda peer: time.sleep(5)),
                             ('refusing', lambda peer: (peer.recv(4096),
                                                        peer.sendall(b'HTTP/1.1 400 Bad Request\r\n\r\n'),
                                                        peer.close()))):
            path = root/f'{name}.sock'
            listener = bound(path)
            listener.listen(1)
            def serve():
                peer, _ = listener.accept()
                try:
                    behave(peer)
                except OSError:
                    pass
            threading.Thread(target=serve, daemon=True).start()
            started = time.time()
            try:
                Client(str(path), 'check', handshake=1)
            except Closed as failure:
                text = str(failure)
            else:
                raise AssertionError(f'a {name} peer was taken for an app server')
            assert time.time() - started < 3, f'a {name} peer held the client for {time.time() - started:.1f}s'
            expected = {'partial': 'closed during the WebSocket upgrade',
                        'abrupt': 'closed during the WebSocket upgrade', 'silent': 'in time',
                        'refusing': 'refused the WebSocket upgrade'}[name]
            assert expected in text, text
            listener.close()
    passed('a peer that closes mid-upgrade, says nothing, or refuses fails the client promptly, with the reason')


def main():
    ownership()
    stop_timeout()
    terminal_launch()
    double_close()
    handshake()


if __name__ == '__main__':
    main()
