#!/usr/bin/env python3
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
SYNC_BATCHES = HERE / "sync_batches.py"

FAKE_ADDER = """
import json
import sys
lines = sys.stdin.buffer.readlines()
print(json.dumps({"added": ["x" for line in lines]}))
"""

FAIL_ON_SECOND_CALL = """
import json
import pathlib
import sys
state = pathlib.Path(sys.argv[1])
count = int(state.read_text()) + 1 if state.exists() else 1
state.write_text(str(count))
lines = sys.stdin.buffer.readlines()
if count == 2:
    sys.exit(7)
print(json.dumps({"added": ["x" for line in lines]}))
"""


def load_sync_batches():
    sys.path.insert(0, str(HERE))
    import sync_batches

    return sync_batches


class SyncBatchesTests(unittest.TestCase):
    def test_record_limit_batches_and_sums_added_lengths(self):
        sync_batches = load_sync_batches()
        lines = [json.dumps({"n": n}) + "\n" for n in range(5)]
        code, summary = sync_batches.sync(lines, [sys.executable, "-c", FAKE_ADDER], 2, 1024)
        self.assertEqual(5, summary["added"])
        self.assertEqual(0, summary["updated"])
        self.assertEqual(0, summary["unchanged"])
        self.assertEqual(0, code)
        self.assertEqual(3, summary["batches"])

    def test_byte_limit_counts_line_endings(self):
        sync_batches = load_sync_batches()
        lines = ["12345\n", "12345\n", "12345\n"]
        code, summary = sync_batches.sync(lines, [sys.executable, "-c", FAKE_ADDER], 100, 11)
        self.assertEqual(3, summary["added"])
        self.assertEqual(0, code)
        self.assertEqual(3, summary["batches"])

    def test_nonzero_command_exit_stops_batches_and_propagates(self):
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp) / "calls"
            lines = "".join(json.dumps({"n": n}) + "\n" for n in range(20_001))
            proc = subprocess.run(
                [
                    sys.executable,
                    str(SYNC_BATCHES),
                    "--",
                    sys.executable,
                    "-c",
                    FAIL_ON_SECOND_CALL,
                    str(state),
                ],
                input=lines.encode(),
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
            )
            self.assertEqual(7, proc.returncode)
            self.assertEqual("2", state.read_text())
            # The summary still reports the batch applied before the failure.
            self.assertEqual(1, json.loads(proc.stdout)["batches"])


if __name__ == "__main__":
    unittest.main()
