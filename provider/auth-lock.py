"""Wait for and hold an advisory auth-file lock until Node closes stdin."""
import fcntl
import os
import select
import sys
import time

deadline = time.monotonic() + int(sys.argv[1]) / 1000
while True:
    # A killed owner closes the pipe even before this helper acquires the lock.
    readable, _, _ = select.select([0], [], [], 0)
    if readable and not os.read(0, 1):
        sys.exit(0)
    try:
        fcntl.flock(3, fcntl.LOCK_EX | fcntl.LOCK_NB)
        break
    except BlockingIOError:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            sys.exit(2)
        readable, _, _ = select.select([0], [], [], min(0.05, remaining))
        if readable and not os.read(0, 1):
            sys.exit(0)
sys.stdout.write("ready\n")
sys.stdout.flush()
sys.stdin.buffer.read()
