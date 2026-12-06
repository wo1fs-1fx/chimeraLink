# SPDX-License-Identifier: MIT
"""Tests of chimeralink_render/cli.py with plain Python and a fake chimeralink
command (a shell script): python3 -B -m unittest discover -s blender/tests -p 'test_cli.py'
"""

import json
import os
import stat
import sys
import tempfile
import time
import unittest

# cli.py alone: the package's __init__.py needs Blender.
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "chimeralink_render"))

import cli  # noqa: E402

FAKE = r"""#!/bin/sh
# A fake chimeralink: logs its arguments and answers from files in its folder.
dir=$(dirname "$0")
printf '%s\n' "$*" >> "$dir/calls.log"
case "$1 $2" in
"render --list")
	cat "$dir/list.json"
	;;
"render --detach")
	if [ -f "$dir/start-error" ]; then cat "$dir/start-error" >&2; exit 1; fi
	echo '{"job_id":"abc123"}'
	;;
"render --watch")
	for f in "$dir"/watch-*.json; do
		[ -f "$f" ] || continue
		cat "$f"
		sleep 0.05
	done
	if [ -f "$dir/watch-error" ]; then cat "$dir/watch-error" >&2; exit 1; fi
	if [ -f "$dir/watch-hang" ]; then exec sleep 30; fi
	;;
"render --cancel")
	echo Cancelled.
	;;
*)
	echo "chimeralink: unknown command: $*" >&2
	exit 2
	;;
esac
"""

COMPUTERS = [
    {"id": "b2" * 32, "name": "Studio PC", "platform": "linux", "self": False, "enabled": True,
     "blenders": [{"version": "5.2.5"}], "devices": ["NVIDIA RTX (OptiX)"], "busy": True},
    {"id": "a1" * 32, "name": "Laptop", "platform": "darwin", "self": True, "enabled": True,
     "blenders": [{"version": "5.2.2", "path": "/Applications/Blender.app"}], "devices": [], "busy": False},
    {"id": "c3" * 32, "name": "Old\u202e PC\x07", "platform": "linux", "self": False, "enabled": False,
     "reason": "Rendering is off on Old PC.", "blenders": [], "devices": [], "busy": False},
    {"name": "no id"},
    "junk",
]


def view(state, saved=0, **extra):
    v = {"id": "abc123", "file": "shot.blend", "state": state, "frames": "1-10", "frames_total": 10,
         "frames_saved": saved, "bytes_total": 1000, "notes": [], "lanes": [], "rev": saved + 1}
    v.update(extra)
    return v


@unittest.skipIf(sys.platform == "win32", "the fake command is a shell script")
class FakeCommand(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = self.tmp.name
        self.command = os.path.join(self.dir, "chimeralink")
        with open(self.command, "w") as f:
            f.write(FAKE)
        os.chmod(self.command, stat.S_IRWXU)
        self.write("list.json", json.dumps(COMPUTERS))

    def tearDown(self):
        self.tmp.cleanup()

    def write(self, name, text):
        with open(os.path.join(self.dir, name), "w") as f:
            f.write(text)

    def calls(self):
        try:
            with open(os.path.join(self.dir, "calls.log")) as f:
                return f.read().splitlines()
        except FileNotFoundError:
            return []


class FindCommandTest(FakeCommand):
    def test_preferred_path(self):
        self.assertEqual(cli.find_command(self.command), self.command)
        with self.assertRaises(cli.CommandError) as e:
            cli.find_command(os.path.join(self.dir, "missing"))
        self.assertIn("fix the path in the add-on's preferences", str(e.exception))

    def test_path_then_usual_places(self):
        saved_path, saved_places = os.environ.get("PATH", ""), cli.USUAL_PLACES
        try:
            os.environ["PATH"] = self.dir
            self.assertEqual(cli.find_command(""), self.command)
            os.environ["PATH"] = os.path.join(self.dir, "nowhere")
            cli.USUAL_PLACES = (os.path.join(self.dir, "nothing-here"), self.command)
            self.assertEqual(cli.find_command(""), self.command)
            cli.USUAL_PLACES = ()
            with self.assertRaises(cli.CommandError) as e:
                cli.find_command("")
            self.assertTrue(str(e.exception).startswith("Can't find ChimeraLink."))
        finally:
            os.environ["PATH"] = saved_path
            cli.USUAL_PLACES = saved_places


class RunTest(FakeCommand):
    def test_error_message_is_the_commands_own(self):
        with self.assertRaises(cli.CommandError) as e:
            cli.run(self.command, ["bogus"], 10)
        self.assertEqual(str(e.exception), "Unknown command: bogus.")

    def test_error_messages(self):
        self.assertEqual(cli.error_message("", 3), "chimeralink stopped with exit code 3.")
        self.assertEqual(cli.error_message("panic: boom\n", 2), "Panic: boom.")
        err = "chimeralink: Linux PC stopped: Blender crashed.\n4 of 10 frames were saved in /tmp/x\n"
        self.assertEqual(cli.error_message(err, 1), "Linux PC stopped: Blender crashed.")
        self.assertEqual(cli.sentence('it said "no"'), 'It said "no".')

    def test_missing_program(self):
        with self.assertRaises(cli.CommandError) as e:
            cli.run(os.path.join(self.dir, "gone"), [], 10)
        self.assertTrue(str(e.exception).startswith("Can't run "))


class ComputersTest(FakeCommand):
    def test_list(self):
        computers = cli.list_computers(self.command)
        self.assertEqual(self.calls(), ["render --list --json"])
        self.assertEqual([c.name for c in computers], ["Laptop", "Old PC", "Studio PC"])
        here, old, studio = computers
        self.assertTrue(here.here and here.enabled)
        self.assertEqual(here.detail(), "Blender 5.2.2 · CPU")
        self.assertEqual(studio.detail(), "Blender 5.2.5 · NVIDIA RTX (OptiX) · rendering now")
        self.assertFalse(old.enabled)
        self.assertEqual(old.detail(), "Rendering is off on Old PC.")

    def test_bad_answers(self):
        for text in ["", "{", '{"a":1}']:
            with self.assertRaises(cli.CommandError):
                cli.parse_computers(text)


class StartTest(FakeCommand):
    def test_start_on_several_computers(self):
        computers = cli.parse_computers(json.dumps(COMPUTERS))
        job = cli.start_render(self.command, "/work/my shot.blend", [c for c in computers if c.enabled], "1-250x2")
        self.assertEqual(job, "abc123")
        self.assertEqual(
            self.calls(),
            ["render --detach --json --here --on " + "b2" * 32 + " --frames 1-250x2 /work/my shot.blend"],
        )

    def test_start_without_frames(self):
        computers = cli.parse_computers(json.dumps(COMPUTERS))
        cli.start_render(self.command, "/a.blend", [computers[0]])
        self.assertEqual(self.calls(), ["render --detach --json --here /a.blend"])

    def test_start_fails(self):
        self.write("start-error", "chimeralink: ChimeraLink isn't running: start it, then try again\n")
        with self.assertRaises(cli.CommandError) as e:
            cli.start_render(self.command, "/a.blend", cli.parse_computers(json.dumps(COMPUTERS))[:1])
        self.assertEqual(str(e.exception), "ChimeraLink isn't running: start it, then try again.")

    def test_frames(self):
        self.assertEqual(cli.frames_of(1, 250), "1-250")
        self.assertEqual(cli.frames_of(1, 250, 3), "1-250x3")
        self.assertEqual(cli.frames_of(7, 7, 2), "7")

    def test_cancel(self):
        cli.cancel_render(self.command, "abc123")
        self.assertEqual(self.calls(), ["render --cancel abc123"])


class WatcherTest(FakeCommand):
    def follow(self):
        w = cli.Watcher(self.command, "abc123")
        self.assertTrue(w.wait(10))
        return w.take()

    def test_follows_to_the_end(self):
        self.write("watch-1.json", json.dumps(view("preparing")) + "\n")
        self.write("watch-2.json", "not json\n" + json.dumps(dict(view("rendering", 4), id="other")) + "\n")
        self.write("watch-3.json", json.dumps(view("done", 10, out_dir="/out")) + "\n")
        changed, last, ended, error = self.follow()
        self.assertTrue(changed and ended)
        self.assertEqual((last["state"], last["frames_saved"], error), ("done", 10, ""))
        self.assertEqual(self.calls(), ["render --watch abc123 --json"])

    def test_failed_job_is_no_watch_error(self):
        self.write("watch-1.json", json.dumps(view("failed", 3, reason="Blender crashed.")) + "\n")
        self.write("watch-error", "chimeralink: Blender crashed.\n")
        _, last, ended, error = self.follow()
        self.assertTrue(ended)
        self.assertEqual((last["state"], error), ("failed", ""))

    def test_lost_track(self):
        self.write("watch-1.json", json.dumps(view("rendering", 2)) + "\n")
        self.write("watch-error", "chimeralink: lost track of the render: EOF\n")
        _, last, ended, error = self.follow()
        self.assertTrue(ended)
        self.assertEqual(last["state"], "rendering")
        self.assertEqual(error, "Lost track of the render: EOF.")

    def test_stop_only_stops_watching(self):
        self.write("watch-1.json", json.dumps(view("rendering", 2)) + "\n")
        self.write("watch-hang", "")
        w = cli.Watcher(self.command, "abc123")
        deadline = time.time() + 10
        while w.take()[1] is None and time.time() < deadline:
            time.sleep(0.02)
        w.stop()
        self.assertTrue(w.wait(10))
        _, last, ended, error = w.take()
        self.assertTrue(ended)
        self.assertEqual((last["state"], error), ("rendering", ""))


class SummaryTest(unittest.TestCase):
    def test_rendering_on_two_computers(self):
        v = view("rendering", 4, lanes=[
            {"name": "Studio PC", "state": "rendering", "frames_saved": 3, "current_frame": 7, "frame_progress": 0.42},
            {"name": "Laptop", "here": True, "state": "idle", "frames_saved": 1},
        ], notes=["Studio PC: 2 textures weren't packed."])
        headline, fraction, lanes, notes = cli.job_summary(v)
        self.assertEqual(headline, "Rendering · 4 of 10 frames saved")
        self.assertAlmostEqual(fraction, 0.4)
        self.assertEqual(lanes, [
            "Studio PC: 3 frames · rendering frame 7 (42%)",
            "Laptop (this computer): 1 frame · waiting for frames",
        ])
        self.assertEqual(notes, ["Studio PC: 2 textures weren't packed."])

    def test_sending(self):
        v = view("sending", lanes=[
            {"name": "A", "state": "sending", "bytes_sent": 500},
            {"name": "B", "state": "sending", "bytes_sent": 2000},
            {"name": "Here", "here": True, "state": "starting"},
        ])
        headline, fraction, lanes, _ = cli.job_summary(v)
        self.assertEqual(headline, "Sending the file")
        self.assertAlmostEqual(fraction, 0.75)
        self.assertEqual(lanes[0], "A: 0 frames · getting the file")
        self.assertEqual(lanes[2], "Here (this computer): 0 frames · starting")

    def test_failed_and_odd_values(self):
        v = view("failed", 2, reason="every computer stopped", lanes=[
            {"name": "A\u202e\x1b[31m", "state": "failed", "reason": "Blender crashed."}, "junk",
        ], frames_total="10", notes=[3, "ok"])
        headline, fraction, lanes, notes = cli.job_summary(v)
        self.assertEqual(headline, "Failed: Every computer stopped.")
        self.assertIsNone(fraction)
        self.assertEqual(lanes, ["A[31m: Blender crashed."])
        self.assertEqual(notes, ["ok"])

    def test_cancelled(self):
        v = view("cancelled", 3, lanes=[
            {"name": "A", "state": "failed", "frames_saved": 2},
            {"name": "B", "state": "failed", "reason": "Blender crashed.", "frames_saved": 1},
        ])
        headline, fraction, lanes, _ = cli.job_summary(v)
        self.assertEqual(headline, "Cancelled · 3 of 10 frames saved")
        self.assertEqual(lanes, ["A: 2 frames", "B: Blender crashed."])

    def test_preparing_and_done(self):
        self.assertEqual(cli.job_summary(view("preparing"))[:2], ("Preparing", None))
        headline, fraction, _, _ = cli.job_summary(view("done", 10))
        self.assertEqual((headline, fraction), ("Done · 10 of 10 frames saved", 1.0))


if __name__ == "__main__":
    unittest.main()
