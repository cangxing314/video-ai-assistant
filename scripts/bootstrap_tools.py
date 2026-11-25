"""Install checksum-verified portable tools under this workspace only."""
import argparse
import hashlib
import json
import platform
import re
import urllib.request
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TOOLS = ROOT / '.tools'
LOCAL = ROOT / '.local'


def fetch(url):
    with urllib.request.urlopen(url, timeout=120) as response:
        return response.read()


def install_archive(url, checksum, target):
    target.mkdir(parents=True, exist_ok=True)
    archive = target / 'download.zip'
    if not archive.exists() or hashlib.sha256(archive.read_bytes()).hexdigest() != checksum:
        print('Downloading', url, flush=True)
        with urllib.request.urlopen(url, timeout=120) as response, archive.open('wb') as output:
            while chunk := response.read(1024 * 1024):
                output.write(chunk)
    if hashlib.sha256(archive.read_bytes()).hexdigest() != checksum:
        raise RuntimeError('SHA256 mismatch; refusing to extract: ' + url)
    with zipfile.ZipFile(archive) as bundle:
        for member in bundle.infolist():
            resolved = (target / member.filename).resolve()
            if not resolved.is_relative_to(target.resolve()):
                raise RuntimeError('Unsafe archive path')
        bundle.extractall(target)
    return {'url': url, 'sha256': checksum, 'directory': str(target.relative_to(ROOT))}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--go', action='store_true')
    parser.add_argument('--ffmpeg', action='store_true')
    args = parser.parse_args()
    if platform.system() != 'Windows' or platform.machine().lower() not in ('amd64', 'x86_64'):
        raise SystemExit('This portable bootstrap targets Windows amd64.')
    LOCAL.mkdir(exist_ok=True)
    lock_path = LOCAL / 'toolchain.json'
    lock = json.loads(lock_path.read_text('utf-8')) if lock_path.exists() else {}
    if args.go:
        releases = json.loads(fetch('https://go.dev/dl/?mode=json'))
        release = next(item for item in releases if item['stable'])
        package = next(item for item in release['files'] if item['os'] == 'windows' and item['arch'] == 'amd64' and item['kind'] == 'archive')
        record = install_archive('https://go.dev/dl/' + package['filename'], package['sha256'], TOOLS / release['version'])
        record['bin'] = record['directory'] + '/go/bin'
        record['version'] = release['version']
        lock['go'] = record
        lock_path.write_text(json.dumps(lock, indent=2), encoding='utf-8')
    if args.ffmpeg:
        url = 'https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip'
        checksum_text = fetch(url + '.sha256').decode('utf-8')
        checksum = re.search(r'\b[0-9a-fA-F]{64}\b', checksum_text).group().lower()
        record = install_archive(url, checksum, TOOLS / ('ffmpeg-' + checksum[:12]))
        binaries = list((ROOT / record['directory']).glob('*/bin/ffmpeg.exe'))
        if len(binaries) != 1:
            raise RuntimeError('Unexpected FFmpeg archive layout')
        record['bin'] = str(binaries[0].parent.relative_to(ROOT)).replace('\\', '/')
        lock['ffmpeg'] = record
        lock_path.write_text(json.dumps(lock, indent=2), encoding='utf-8')
    print('Portable tool metadata: .local/toolchain.json', flush=True)


if __name__ == '__main__':
    main()

