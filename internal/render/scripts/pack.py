# ChimeraLink: read a .blend file's scene and pack it into one file (docs/SPEC.md §9.5).
# Run as: blender -b -Y --factory-startup FILE.blend --python pack.py -- MODE OUT INFO
#   MODE "inspect" only reads the scene; "pack" also packs and saves a copy to OUT.
#   INFO is where the JSON description goes.
# The original file is never written.
import json
import os
import sys
import threading

import bpy


def watch_stdin():
    """Exit when ChimeraLink goes away: it holds Blender's standard input open."""
    # os.read on the raw descriptor: a thread blocked in sys.stdin's buffered reader
    # makes Python abort at exit.
    try:
        while os.read(0, 4096):
            pass
    except OSError:
        pass
    os._exit(70)


threading.Thread(target=watch_stdin, daemon=True).start()

args = sys.argv[sys.argv.index("--") + 1:]
mode, out_path, info_path = args[0], args[1], args[2]

scene = bpy.context.scene
render = scene.render
ims = render.image_settings
info = {
    "version": "%d.%d" % tuple(bpy.data.version[:2]),
    "scene": scene.name,
    "frame_start": scene.frame_start,
    "frame_end": scene.frame_end,
    "frame_step": scene.frame_step,
    "engine": render.engine,
    "resolution_x": int(render.resolution_x * render.resolution_percentage / 100),
    "resolution_y": int(render.resolution_y * render.resolution_percentage / 100),
    "fps": round(render.fps / (render.fps_base or 1), 3),
    "format": ims.file_format,
    "media_type": getattr(ims, "media_type", ""),
    "warnings": [],
    "unpacked": [],
}


def blender_dirs():
    """Folders of this Blender's own files (every Blender has its own copy)."""
    dirs = []
    for kind in ("LOCAL", "SYSTEM"):
        try:
            d = bpy.utils.resource_path(kind)
        except Exception:
            continue
        if d:
            dirs.append(os.path.normpath(d) + os.sep)
    return dirs


def external_paths():
    """Absolute paths of the user's files the scene uses that aren't inside the .blend."""
    try:
        paths = bpy.utils.blend_paths(absolute=True, packed=False, local=False)
    except Exception:
        return []
    own = blender_dirs()
    out = set()
    for p in paths:
        if not p:
            continue
        p = os.path.normpath(p)
        if not any(p.startswith(d) for d in own):
            out.add(p)
    return sorted(out)


def write_info():
    with open(info_path, "w", encoding="utf-8") as f:
        json.dump(info, f)


if mode == "pack":
    for op, what in ((bpy.ops.file.pack_libraries, "linked libraries"), (bpy.ops.file.pack_all, "files")):
        try:
            op()
        except Exception as exc:  # missing files are reported, never fatal
            info["warnings"].append("Couldn't pack all %s: %s" % (what, str(exc).strip()[:300]))
    try:
        bpy.ops.file.make_paths_absolute()
    except Exception:
        pass
    info["unpacked"] = external_paths()[:200]
    bpy.ops.wm.save_as_mainfile(filepath=out_path, copy=True, compress=True)
else:
    info["unpacked"] = external_paths()[:200]
write_info()
print("CHIMERALINK PACKED", flush=True)
