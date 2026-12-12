"""Adapted from b.ar9's define-bug fixture: own the output volume, then drop root."""
import os
import pwd
import sys

user = pwd.getpwnam('sandbox')
os.makedirs('/out', exist_ok=True)
os.chown('/out', user.pw_uid, user.pw_gid)
os.setgroups([user.pw_gid])
os.setgid(user.pw_gid)
os.setuid(user.pw_uid)
os.execvp(sys.argv[1], sys.argv[1:])
