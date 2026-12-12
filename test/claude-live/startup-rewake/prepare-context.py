"""Package source only; run this on the host, never the regression itself.

Uses git archive, with only this new fixture overlaid for --revision red evidence.
Without --revision, overlays the worktree's tracked and untracked source files.
"""
import argparse
import hashlib
import io
import json
from pathlib import Path
import os
import shutil
import subprocess
import tarfile

parser = argparse.ArgumentParser()
parser.add_argument('--root', type=Path, required=True)
parser.add_argument('--context', type=Path, required=True)
parser.add_argument('--revision')
parser.add_argument('--part', choices=('fresh', 'resume', 'qualification'), required=True)
parser.add_argument('--reps', type=int, default=2)
args = parser.parse_args()
assert args.context.is_absolute() and args.reps >= 2
root = args.root.resolve()
fixture = Path(__file__).resolve().parent
relative_fixture = Path('test/claude-live/startup-rewake')
revision = args.revision or subprocess.check_output(['git', '-C', str(root), 'rev-parse', 'HEAD'], text=True).strip()
args.context.mkdir(parents=True, exist_ok=False)
source = subprocess.check_output(['git', '-C', str(root), 'archive', '--format=tar', revision])
files = {}
links = {}
with tarfile.open(fileobj=io.BytesIO(source)) as archive:
    for member in archive:
        if member.isfile():
            files[member.name] = (archive.extractfile(member).read(), member.mode)
        elif member.issym():
            links[member.name] = (member.linkname, member.mode)
if not args.revision:
    names = subprocess.check_output(['git', '-C', str(root), 'ls-files', '-z', '-c', '-o', '--exclude-standard']).split(b'\0')
    present = {name.decode() for name in names if name}
    files = {name: value for name, value in files.items() if name in present}
    links = {name: value for name, value in links.items() if name in present}
    for name in present:
        path = root / name
        if path.is_symlink():
            links[name] = (os.readlink(path), path.lstat().st_mode & 0o777)
            files.pop(name, None)
        elif path.is_file():
            files[name] = (path.read_bytes(), path.stat().st_mode & 0o777)
            links.pop(name, None)
        elif not path.exists():
            files.pop(name, None)
            links.pop(name, None)
for path in fixture.iterdir():
    if path.is_file():
        files[str(relative_fixture / path.name)] = (path.read_bytes(), path.stat().st_mode & 0o777)
manifest = {name: hashlib.sha256(data).hexdigest() for name, (data, _) in sorted(files.items())}
with tarfile.open(args.context / 'source.tar', 'w') as archive:
    for name, (data, mode) in sorted(files.items()):
        member = tarfile.TarInfo(name)
        member.size, member.mode = len(data), mode
        archive.addfile(member, io.BytesIO(data))
    for name, (target, mode) in sorted(links.items()):
        member = tarfile.TarInfo(name)
        member.type, member.linkname, member.mode = tarfile.SYMTYPE, target, mode
        archive.addfile(member)
for name in ('Dockerfile', 'runner.py', 'sibling.py', 'evidence.py', 'entry.py'):
    shutil.copy2(fixture / name, args.context / name)
(args.context / 'REVISION').write_text(revision + '\n')
(args.context / 'selection.json').write_text(json.dumps(dict(part=args.part, reps=args.reps)))
(args.context / 'source-identity.json').write_text(json.dumps(
    dict(revision=revision, files=manifest, symlinks={name: target for name, (target, _) in links.items()}), indent=2))
print(json.dumps(dict(context=str(args.context), revision=revision, part=args.part, files=len(files))))
