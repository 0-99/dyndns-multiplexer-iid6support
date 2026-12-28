"""Exercise the version policy against the repository's actual Dockerfile."""

import re
import unittest
from pathlib import Path

from verify_dependabot import eligible_update


class BuilderUpdates(unittest.TestCase):
    def test_current_dockerfile(self):
        # Use fixed versions so a routine Dependabot bump cannot stale the fixtures.
        source = (Path(__file__).resolve().parents[2] / "Dockerfile").read_bytes()
        base = re.sub(rb"golang:[0-9.]+-alpine", b"golang:1.26.3-alpine", source)
        patch = base.replace(b"golang:1.26.3", b"golang:1.26.4")
        minor = base.replace(b"golang:1.26.3", b"golang:1.27.0")
        self.assertTrue(eligible_update(base, patch))
        self.assertTrue(eligible_update(base, minor))

        # Even a valid version bump must not authorize unrelated edits.
        for change in (
            base,
            patch.replace(b"1.26.4", b"1.26.2"),
            patch.replace(b"1.26.4", b"2.0.0"),
            patch.replace(b"1.26.4", b"1.27.0-rc1"),
            patch.replace(b"-alpine", b"-bookworm"),
            patch.replace(b"FROM scratch", b"FROM alpine"),
            patch + b"\n# unrelated change\n",
        ):
            with self.subTest(change=change.splitlines()[0]):
                self.assertFalse(eligible_update(base, change))
