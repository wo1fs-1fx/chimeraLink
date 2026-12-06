# SPDX-License-Identifier: MIT
"""Tests of the add-on inside Blender: installs chimeralink-blender.zip as an extension
and drives its operators and panel with a fake chimeralink command (a shell script).

Run it with an empty Blender user folder, so nothing touches your own Blender setup:

  BLENDER_USER_RESOURCES=$(mktemp -d) blender -b --factory-startup \\
      --python-exit-code 1 --python blender/tests/test_addon.py -- chimeralink-blender.zip

blender/embed_test.go runs it when CHIMERALINK_TEST_BLENDER names Blender's program.
"""

import json
import os
import stat
import sys
import tempfile
import time
import unittest

import bpy

ZIP = sys.argv[sys.argv.index("--") + 1]
MODULE = "bl_ext.user_default.chimeralink_render"
HERE_ID = "a1" * 32
STUDIO_ID = "b2" * 32
OFF_ID = "c3" * 32

FAKE = r"""#!/bin/sh
dir=$(dirname "$0")
printf '%s\n' "$*" >> "$dir/calls.log"
case "$1 $2" in
"render --list") cat "$dir/list.json" ;;
"render --detach") echo '{"job_id":"job-1"}' ;;
"render --watch")
	for f in "$dir"/watch-*.json; do [ -f "$f" ] && cat "$f"; done
	;;
"render --cancel") echo Cancelled. ;;
*) echo "chimeralink: unknown command: $*" >&2; exit 2 ;;
esac
"""

COMPUTERS = [
    {"id": HERE_ID, "name": "Laptop", "self": True, "enabled": True,
     "blenders": [{"version": "5.2.2"}], "devices": ["Apple M3 (Metal)"]},
    {"id": STUDIO_ID, "name": "Studio PC", "enabled": True,
     "blenders": [{"version": "5.2.5"}], "devices": ["NVIDIA RTX (OptiX)"]},
    {"id": OFF_ID, "name": "Old PC", "enabled": False, "reason": "Rendering is off on Old PC.",
     "blenders": [], "devices": []},
]


class Layout:
    """Stands in for a panel's layout and records what is drawn."""

    def __init__(self, log):
        self.log = log
        self.enabled = True
        self.scale_y = 1.0

    def row(self, **kw):
        return Layout(self.log)

    column = box = split = row

    def label(self, text="", icon="NONE", **kw):
        self.log.append(("label", text))

    def operator(self, idname, text="", icon="NONE", **kw):
        self.log.append(("operator", idname, text, icon))
        return type("Props", (), {})()

    def prop(self, data, name, **kw):
        self.log.append(("prop", name))

    def progress(self, factor=0.0, type="BAR", text=""):
        self.log.append(("progress", round(factor, 3), text))

    def separator(self, **kw):
        pass


class AddonTest(unittest.TestCase):
    """The steps run in name order, each building on the last."""

    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.dir = cls.tmp.name
        cls.command = os.path.join(cls.dir, "chimeralink")
        with open(cls.command, "w") as f:
            f.write(FAKE)
        os.chmod(cls.command, stat.S_IRWXU)
        with open(os.path.join(cls.dir, "list.json"), "w") as f:
            json.dump(COMPUTERS, f)
        cls.out = os.path.join(cls.dir, "scene frames")
        os.mkdir(cls.out)
        result = bpy.ops.extensions.package_install_files(filepath=ZIP, repo="user_default", enable_on_install=True)
        assert result == {"FINISHED"}, result
        cls.mod = sys.modules[MODULE]

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def calls(self):
        path = os.path.join(self.dir, "calls.log")
        if not os.path.exists(path):
            return []
        with open(path) as f:
            lines = f.read().splitlines()
        os.remove(path)
        return lines

    def watch(self, *views):
        for name in os.listdir(self.dir):
            if name.startswith("watch-"):
                os.remove(os.path.join(self.dir, name))
        for i, v in enumerate(views):
            with open(os.path.join(self.dir, "watch-%d.json" % i), "w") as f:
                f.write(json.dumps(v) + "\n")

    def follow(self):
        """Runs the add-on's timer (Blender runs none in the background) until the
        render was started and followed to its end."""
        state = self.mod.state
        deadline = time.time() + 20
        while time.time() < deadline:
            self.mod._tick()
            with state.lock:
                if not state.starting and state.watcher is None and not state.dirty:
                    return state.job, state.message
            time.sleep(0.05)
        self.fail("the render didn't end")

    def draw(self):
        log = []
        panel = type("Panel", (), {"layout": Layout(log), "draw_job": self.mod.CHIMERALINK_PT_render.draw_job})()
        self.mod.CHIMERALINK_PT_render.draw(panel, bpy.context)
        return log

    def set_command(self, path):
        bpy.context.preferences.addons[MODULE].preferences.command = path

    def test_1_registered(self):
        self.assertTrue(hasattr(bpy.types, "CHIMERALINK_PT_render"))
        self.assertIn(self.mod.draw_render_menu, bpy.types.TOPBAR_MT_render.draw._draw_funcs)
        self.assertEqual(bpy.context.window_manager.chimeralink_frames, "SCENE")

    def test_2_unsaved_file_is_refused(self):
        self.set_command(self.command)
        self.assertEqual(bpy.data.filepath, "")
        with self.assertRaisesRegex(RuntimeError, "Save the file first."):
            bpy.ops.chimeralink.render("EXEC_DEFAULT")
        self.assertEqual(self.calls(), [])

    def test_3_missing_command(self):
        self.set_command(os.path.join(self.dir, "nothing"))
        self.addCleanup(self.set_command, self.command)
        with self.assertRaisesRegex(RuntimeError, "There's no chimeralink program at"):
            bpy.ops.chimeralink.refresh()
        self.assertIn("There's no chimeralink program at", " ".join(t[1] for t in self.draw() if t[0] == "label"))
        self.assertEqual(self.calls(), [])

    def test_4_render_on_every_computer(self):
        path = os.path.join(self.dir, "my scene.blend")
        bpy.ops.wm.save_as_mainfile(filepath=path)
        scene = bpy.context.scene
        scene.frame_start, scene.frame_end = 1, 12
        bpy.ops.ed.undo_push(message="Frames")  # what editing does in Blender's window
        self.assertTrue(bpy.data.is_dirty)
        saved_at = os.stat(path).st_mtime_ns
        self.watch(
            {"id": "job-1", "file": "my scene.blend", "state": "preparing", "lanes": []},
            {"id": "job-1", "file": "my scene.blend", "state": "rendering", "frames_total": 12, "frames_saved": 5,
             "lanes": [{"name": "Laptop", "here": True, "state": "rendering", "frames_saved": 2,
                        "current_frame": 7, "frame_progress": 0.5},
                       {"name": "Studio PC", "state": "rendering", "frames_saved": 3}]},
            {"id": "job-1", "file": "my scene.blend", "state": "done", "frames_total": 12, "frames_saved": 12,
             "out_dir": self.out, "notes": ["Studio PC: 1 texture wasn't packed."],
             "lanes": [{"name": "Laptop", "here": True, "state": "done", "frames_saved": 5},
                       {"name": "Studio PC", "state": "done", "frames_saved": 7}]},
        )
        self.assertEqual(bpy.ops.chimeralink.render("EXEC_DEFAULT"), {"FINISHED"})
        job, message = self.follow()
        self.assertEqual(message, "")
        # (In the background Blender keeps is_dirty set after saving.)
        self.assertNotEqual(os.stat(path).st_mtime_ns, saved_at, "the file must be saved first")
        self.assertEqual(self.calls(), [
            "render --list --json",
            "render --detach --json --here --on %s --frames 1-12 %s" % (STUDIO_ID, path),
            "render --watch job-1 --json",
        ])
        self.assertEqual((job["state"], job["frames_saved"]), ("done", 12))

        log = self.draw()
        self.assertIn(("operator", "chimeralink.toggle_computer", "Laptop (this computer)", "CHECKBOX_HLT"), log)
        self.assertIn(("operator", "chimeralink.toggle_computer", "Studio PC", "CHECKBOX_HLT"), log)
        self.assertIn(("operator", "chimeralink.toggle_computer", "Old PC", "CHECKBOX_DEHLT"), log)
        labels = [t[1] for t in log if t[0] == "label"]
        self.assertIn("Blender 5.2.5 · NVIDIA RTX (OptiX)", labels)
        self.assertIn("Rendering is off on Old PC.", labels)
        self.assertIn("Frames 1–12", labels)
        self.assertIn("Laptop (this computer): 5 frames", labels)
        self.assertIn("Studio PC: 1 texture wasn't packed.", labels)
        self.assertIn(("progress", 1.0, "Done · 12 of 12 frames saved"), log)
        ops = [t[1] for t in log if t[0] == "operator"]
        self.assertIn("chimeralink.show_frames", ops)
        self.assertNotIn("chimeralink.cancel", ops)

    def test_5_current_frame_on_ticked_computers(self):
        bpy.ops.chimeralink.toggle_computer(computer_id=STUDIO_ID)
        bpy.context.window_manager.chimeralink_frames = "CURRENT"
        bpy.context.scene.frame_current = 5
        self.watch({"id": "job-1", "file": "my scene.blend", "state": "rendering", "frames_total": 1, "lanes": []},
                   {"id": "job-1", "file": "my scene.blend", "state": "cancelled", "frames_total": 1, "lanes": []})
        self.assertEqual(bpy.ops.chimeralink.render("EXEC_DEFAULT"), {"FINISHED"})
        job, _ = self.follow()
        self.assertEqual(self.calls(), [
            "render --detach --json --here --frames 5 %s" % bpy.data.filepath,
            "render --watch job-1 --json",
        ])
        self.assertEqual(job["state"], "cancelled")
        self.assertIn("Frame 5", [t[1] for t in self.draw() if t[0] == "label"])

    def test_6_nothing_ticked(self):
        bpy.ops.chimeralink.toggle_computer(computer_id=HERE_ID)
        self.assertFalse(bpy.ops.chimeralink.render.poll())
        bpy.ops.chimeralink.toggle_computer(computer_id=HERE_ID)
        bpy.ops.chimeralink.toggle_computer(computer_id=STUDIO_ID)
        self.assertTrue(bpy.ops.chimeralink.render.poll())

    def test_7_cancel(self):
        with self.mod.state.lock:
            self.mod.state.job = {"id": "job-1", "state": "rendering"}
        log = self.draw()
        self.assertIn("chimeralink.cancel", [t[1] for t in log if t[0] == "operator"])
        self.assertEqual(bpy.ops.chimeralink.cancel(), {"FINISHED"})
        self.assertEqual(self.calls(), ["render --cancel job-1"])

    def test_8_checks(self):
        scene = bpy.context.scene
        bpy.context.preferences.edit.use_negative_frames = True
        bpy.context.window_manager.chimeralink_frames = "CURRENT"
        scene.frame_current = -5
        self.assertEqual(self.mod.check_render(bpy.context), "ChimeraLink renders frames from 0 up, not frame -5.")
        bpy.context.window_manager.chimeralink_frames = "SCENE"
        self.assertEqual(self.mod.check_render(bpy.context), "")
        self.assertEqual(self.mod.unbaked_simulations(scene), [])
        cube = bpy.data.objects["Cube"]
        cube.modifiers.new("Cloth", "CLOTH")
        self.assertEqual(self.mod.unbaked_simulations(scene), ["Cube (Cloth)"])
        cube.modifiers["Cloth"].show_render = False
        self.assertEqual(self.mod.unbaked_simulations(scene), [])

    def test_9_disable(self):
        bpy.ops.preferences.addon_disable(module=MODULE)
        self.assertFalse(hasattr(bpy.types, "CHIMERALINK_PT_render"))
        self.assertFalse(hasattr(bpy.types.WindowManager, "chimeralink_frames"))


if __name__ == "__main__":
    result = unittest.main(argv=[sys.argv[0]], exit=False, verbosity=2).result
    sys.exit(0 if result.wasSuccessful() else 1)
