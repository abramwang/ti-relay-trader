"""Exec a detached Relay service without inheriting deployment locks."""

import os
import sys


if __name__ == "__main__":
    # setsid detaches the terminal, not flock descriptors. Close only this
    # child's copies: the launcher still holds its locks through readiness.
    os.closerange(3, max(map(int, os.listdir("/proc/self/fd"))) + 1)
    os.execvp(sys.argv[1], sys.argv[1:])
