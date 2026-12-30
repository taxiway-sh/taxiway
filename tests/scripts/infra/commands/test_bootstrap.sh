#!/usr/bin/env bash
# Run the real bootstrap against controlled package-manager and tool binaries.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../../../.."
python3 - <<'PY'
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

dispatch = r'''
import json, os, pathlib, sys
root = pathlib.Path(os.environ['BOOTSTRAP_FIXTURE'])
state = json.loads((root / 'state.json').read_text())
release = {'arm64': 'aarch64'}.get(state.get('machine'), state.get('machine', 'x86_64'))
name = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
with (root / 'calls').open('a') as log:
    log.write(name + ' ' + ' '.join(args) + '\n')
if name == 'sudo':
    if args[0] == '-E': args = args[1:]
    if args[0] == 'bash':
        sys.stdin.buffer.read()
        (root / 'setup').touch()
    elif args[:2] == ['test', '-s']:
        sys.exit(0 if state.get('key', True) else 1)
    elif args[0] == 'grep':
        if 'deb.nodesource.com' in args[2]:
            assert args[2] == 'https://deb.nodesource.com/node_24.x'
        sys.exit(0 if state.get('repo', True) else 1)
    elif args[0] == 'install':
        assert args[1:3] == ['-m', '0755'] and args[4] == '/usr/local/bin/asciinema', args
        assert 'release for ' + release + '\n' in pathlib.Path(args[3]).read_text()
        (root / 'install-asciinema').touch()
        state['asciinema'] = state.get('installed_asciinema', '3.2.1')
        if state.get('broken_tool') == 'asciinema': del state['broken_tool']
        (root / 'state.json').write_text(json.dumps(state))
        path = root / 'bin' / 'asciinema'
        if not path.exists(): path.symlink_to('fixture-tool')
    elif args[0] == 'apt-get' and args[-1] == 'asciinema':
        if state.get('asciinema_package_failure'): sys.exit(100)
        # apt keeps an installed package unchanged, even if it is broken.
        if state.get('broken_tool') == 'asciinema': sys.exit(0)
        (root / 'package-asciinema').touch()
        state['asciinema'] = '2.4.0'
        (root / 'state.json').write_text(json.dumps(state))
        (root / 'bin' / 'asciinema').symlink_to('fixture-tool')
    elif args[0] == 'apt-get' and args[-1].startswith('nodejs='):
        assert '--allow-downgrades' in args
        assert args[-1] == 'nodejs=' + state.get('candidate', '24.24.0-1nodesource1')
        (root / 'install-node').touch()
        # apt keeps an already-current package unchanged unless reinstallation
        # is requested, even if files such as npm have disappeared.
        if state.get('package_version') == args[-1].split('=', 1)[1] and '--reinstall' not in args:
            sys.exit(0)
        for tool in ('node', 'npm'):
            path = root / 'bin' / tool
            if not path.exists(): path.symlink_to('fixture-tool')
        state['node'] = state.get('installed_node', 'v24.24.0')
        state['npm'] = True
        state['npm_broken'] = state.get('installed_npm_broken', False)
        (root / 'state.json').write_text(json.dumps(state))
elif name == 'uname':
    print(state.get('machine', 'x86_64'))
elif name == 'curl' and '-o' in args:
    if state.get('asciinema_download_failure'): sys.exit(22)
    machine = release
    assert ('https://github.com/asciinema/asciinema/releases/download/v3.2.1/asciinema-'
            + machine + '-unknown-linux-gnu') in args, args
    for limit in ('--speed-limit', '--speed-time', '--max-time', '--retry-max-time'): assert limit in args, args
    pathlib.Path(args[-1]).write_text('#!/bin/sh\n# release for ' + machine + '\n: >"' + str(root / 'release-ran') + '"\nexit ' + ('1' if state.get('asciinema_does_not_run') else '0') + '\n')
elif name == 'sha256sum':
    # The fixture's file cannot have the real digest: check that the pinned one is asked for.
    digest = {'x86_64': '1b405bbda565b33c3c4718de67fedc3535580603c0694b1ff3fb04f363430a20',
              'aarch64': 'b516a6d896844c0ffbc96e0a55afe4cbcc79216abde0fc64fdda4e39bee421ea'}[release]
    wanted, file = sys.stdin.read().split()
    assert wanted == digest and '--check' in args
    if file == '/usr/local/bin/asciinema': sys.exit(0 if state.get('asciinema_in_place') else 1)
    assert pathlib.Path(file).exists()
    sys.exit(1 if state.get('asciinema_wrong_digest') else 0)
elif name == 'asciinema':
    if name == state.get('broken_tool'): sys.exit(1)
    print('asciinema ' + state['asciinema'])
elif name == 'curl':
    if state.get('setup_download_failure'): sys.exit(22)
    assert args[-1] == 'https://deb.nodesource.com/setup_24.x'
    print('# controlled setup payload')
elif name == 'apt-cache':
    assert args == ['madison', 'nodejs']
    print('nodejs | ' + state.get('candidate', '24.24.0-1nodesource1') +
          ' | ' + state.get('candidate_url', 'https://deb.nodesource.com/node_24.x') +
          ' nodistro/main amd64 Packages')
elif name == 'node':
    print(state['node'])
elif name == 'npm':
    if state.get('npm_broken'): sys.exit(1)
    print('11.21.3')
else:
    if name == state.get('broken_tool'): sys.exit(1)
    print(name + ' fixture version')
'''

def run_bootstrap(directory, state):
    root = Path(directory)
    bin_dir = root / 'bin'
    bin_dir.mkdir()
    home = root / 'home'
    home.mkdir()
    (root / 'tmp').mkdir()
    if state.get('node') == 'v24.24.0':
        state['package_version'] = '24.24.0-1nodesource1'
    (root / 'state.json').write_text(json.dumps(state))
    tool = bin_dir / 'fixture-tool'
    tool.write_text('#!' + sys.executable + '\n' + dispatch)
    tool.chmod(0o700)
    for command in ('bash', 'dirname', 'awk', 'grep', 'head', 'cat', 'mktemp', 'rm', 'chmod'):
        (bin_dir / command).symlink_to(shutil.which(command))
    for command in ('sudo', 'curl', 'apt-cache', 'docker', 'python3', 'java', 'git', 'tmux', 'uname', 'sha256sum'):
        if command != state.get('missing'):
            (bin_dir / command).symlink_to('fixture-tool')
    for command in ('node', 'npm', 'asciinema'):
        if state.get(command): (bin_dir / command).symlink_to('fixture-tool')
    result = subprocess.run(['bash', 'infra/commands/bootstrap.sh'],
        env=dict(os.environ, PATH=str(bin_dir), HOME=str(home), TMPDIR=str(root / 'tmp'), BOOTSTRAP_FIXTURE=str(root)),
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    return root, result

cases = [
    ('fresh', {}, True, True),
    ('healthy', {'node': 'v24.24.0', 'npm': True}, True, False),
    ('missing-npm', {'node': 'v24.24.0'}, True, True),
    ('wrong-version', {'node': 'v18.19.1', 'npm': True}, True, True),
    ('previous-major', {'node': 'v22.24.0', 'npm': True}, True, True),
    ('newer-major', {'node': 'v26.15.1', 'npm': True}, True, True),
    ('missing-key', {'key': False}, False, False),
    ('missing-repository', {'repo': False}, False, False),
    ('candidate-with-epoch', {'candidate': '1:24.24.0-1nodesource1'}, True, True),
    ('other-repository-candidate', {'candidate_url': 'https://packages.example.test/node_24.x'}, False, False),
    ('distribution-candidate', {'candidate': '18.19.1+dfsg-6ubuntu5'}, False, False),
    ('setup-download-fails', {'setup_download_failure': True}, False, False),
    ('wrong-installed-version', {'installed_node': 'v18.19.1'}, False, True),
    ('broken-npm', {'node': 'v24.24.0', 'npm': True, 'npm_broken': True}, True, True),
    ('installed-npm-broken', {'installed_npm_broken': True}, False, True),
    ('missing-required-tool', {'node': 'v24.24.0', 'npm': True, 'missing': 'git'}, False, False),
    ('broken-required-tool', {'node': 'v24.24.0', 'npm': True, 'broken_tool': 'java'}, False, False),
]
for name, state, success, installs in cases:
    with tempfile.TemporaryDirectory(prefix='taxiway-bootstrap-') as directory:
        root, result = run_bootstrap(directory, state)
        home = root / 'home'
        assert (result.returncode == 0) == success, (name, result.returncode, result.stdout)
        assert (root / 'install-node').exists() == installs, (name, result.stdout)
        if success:
            assert 'Node.js 24 and a working npm are required' not in result.stdout
            assert (home / '.profile').exists(), (name, result.stdout)
        else:
            assert not (home / '.profile').exists(), (name, result.stdout)
        if name == 'healthy': assert not (root / 'setup').exists()
        print('PASS: bootstrap ' + name)

healthy = {'node': 'v24.24.0', 'npm': True}
asciinema_cases = [
    # name, state, success, installs asciinema, expected texts
    ('asciinema-missing', {}, True, True, 'Installing asciinema 3.2.1'),
    ('asciinema-older', {'asciinema': '2.4.0'}, True, True, 'Installing asciinema 3.2.1'),
    ('asciinema-current', {'asciinema': '3.2.1'}, True, False, 'asciinema already installed'),
    ('asciinema-aarch64', {'machine': 'aarch64'}, True, True, 'Installing asciinema 3.2.1'),
    ('asciinema-arm64', {'machine': 'arm64'}, True, True, 'Installing asciinema 3.2.1'),
    ('asciinema-download-fails', {'asciinema_download_failure': True}, True, False, 'could not download asciinema 3.2.1', 'installed asciinema 2.4.0 from the distribution'),
    ('asciinema-download-and-package-fail', {'asciinema_download_failure': True, 'asciinema_package_failure': True}, False, False, 'Recordings need asciinema'),
    ('asciinema-download-fails-older', {'asciinema': '2.4.0', 'asciinema_download_failure': True}, True, False, 'keeping asciinema 2.4.0'),
    ('asciinema-wrong-digest', {'asciinema_wrong_digest': True}, True, False, 'does not match its pinned digest', 'installed asciinema 2.4.0 from the distribution'),
    ('asciinema-wrong-digest-older', {'asciinema': '2.4.0', 'asciinema_wrong_digest': True}, True, False, 'does not match its pinned digest', 'keeping asciinema 2.4.0'),
    ('asciinema-other-architecture', {'machine': 'riscv64'}, True, False, 'no asciinema 3.2.1 release for riscv64', 'installed asciinema 2.4.0 from the distribution'),
    ('asciinema-other-architecture-older', {'asciinema': '2.4.0', 'machine': 'riscv64'}, True, False, 'keeping asciinema 2.4.0'),
    ('asciinema-does-not-run', {'asciinema_does_not_run': True}, True, False, 'asciinema 3.2.1 does not run in this lab', 'installed asciinema 2.4.0 from the distribution'),
    ('asciinema-does-not-run-older', {'asciinema': '2.4.0', 'asciinema_does_not_run': True}, True, False, 'asciinema 3.2.1 does not run in this lab', 'keeping asciinema 2.4.0'),
    ('asciinema-broken', {'asciinema': '2.4.0', 'broken_tool': 'asciinema'}, True, True, 'Installing asciinema 3.2.1'),
    ('asciinema-broken-download-fails', {'asciinema': '2.4.0', 'broken_tool': 'asciinema', 'asciinema_download_failure': True}, False, False, 'could not download asciinema 3.2.1', 'Recordings need asciinema'),
    ('asciinema-hidden-by-another', {'asciinema': '2.4.0', 'installed_asciinema': '2.4.0'}, True, True, 'but the lab uses ', '/bin/asciinema (asciinema 2.4.0), which comes first in PATH'),
    ('asciinema-in-place-but-hidden', {'asciinema': '2.4.0', 'asciinema_in_place': True}, True, False, 'but the lab uses ', '/bin/asciinema (asciinema 2.4.0), which comes first in PATH'),
]
for name, state, success, installs, *texts in asciinema_cases:
    with tempfile.TemporaryDirectory(prefix='taxiway-bootstrap-') as directory:
        root, result = run_bootstrap(directory, {**healthy, **state})
        assert (result.returncode == 0) == success, (name, result.returncode, result.stdout)
        assert (root / 'install-asciinema').exists() == installs, (name, result.stdout)
        for text in texts: assert text in result.stdout, (name, result.stdout)
        if state.get('asciinema_wrong_digest'): assert not (root / 'release-ran').exists(), (name, result.stdout)
        assert not list((root / 'tmp').iterdir()), (name, result.stdout)
        assert (root / 'package-asciinema').exists() == ('from the distribution' in texts[-1]), (name, result.stdout)
        print('PASS: bootstrap ' + name)
PY
