# ChimeraLink: prepare a render job before Blender renders its frames (docs/SPEC.md §9.4).
# Run as: blender -b -Y --factory-startup JOB.blend --python setup.py -f FRAMES -- SETUP.json
# SETUP.json: {"out_dir": "...", "extra_dir": "...", "format": "" | "PNG" | ...}
# Prints "CHIMERALINK <WHAT> ..." lines that ChimeraLink reads.
import json
import os
import sys
import threading

import bpy


def say(*parts):
    print("CHIMERALINK", *parts, flush=True)


def fail(message):
    say("ERROR", message)
    sys.stdout.flush()
    os._exit(3)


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

cfg = json.load(open(sys.argv[sys.argv.index("--") + 1], encoding="utf-8"))
out_dir = cfg["out_dir"]
extra_dir = cfg["extra_dir"]
wanted_format = cfg.get("format") or ""

say("BLENDER", bpy.app.version_string)
scene = bpy.context.scene
render = scene.render
say("ENGINE", render.engine)

if getattr(render, "use_multiview", False):
    fail("Stereo 3D output isn't supported yet.")

# The GPU: the first kind of device Cycles finds, in this order.
KINDS = (("OPTIX", "OptiX"), ("CUDA", "CUDA"), ("HIP", "HIP"), ("ONEAPI", "oneAPI"), ("METAL", "Metal"))
device_kind = None
device_label = "CPU"
gpu_names = ""
try:
    prefs = bpy.context.preferences.addons["cycles"].preferences
except (KeyError, AttributeError):
    prefs = None
if prefs is not None:
    for kind, label in KINDS:
        try:
            prefs.compute_device_type = kind
            prefs.get_devices()
        except Exception:
            continue
        devices = [d for d in prefs.devices if d.type == kind]
        if devices:
            for d in prefs.devices:
                d.use = d.type == kind
            device_kind = kind
            gpu_names = ", ".join(d.name for d in devices)
            device_label = "%s with %s" % (gpu_names, label)
            break
    if device_kind is None:
        try:
            prefs.compute_device_type = "NONE"
        except TypeError:
            pass

if render.engine == "CYCLES":
    for sc in bpy.data.scenes:
        cyc = getattr(sc, "cycles", None)
        if cyc is None:
            continue
        cyc.device = "GPU" if device_kind else "CPU"
        if getattr(cyc, "denoiser", "") == "OPTIX" and device_kind != "OPTIX":
            cyc.denoiser = "OPENIMAGEDENOISE"
            if sc == scene and getattr(cyc, "use_denoising", False):
                say("NOTE", "The OptiX denoiser isn't available here, so OpenImageDenoise denoises the frames.")
    say("DEVICE", device_label)
else:
    say("DEVICE", gpu_names or "GPU")  # EEVEE and Workbench draw with the GPU

# The output: numbered image files in out_dir.
ims = render.image_settings
video = False
if getattr(ims, "media_type", "") == "VIDEO":
    ims.media_type = "IMAGE"
    video = True
elif ims.file_format in ("FFMPEG", "AVI_JPEG", "AVI_RAW"):
    video = True
if wanted_format:
    if getattr(ims, "media_type", "IMAGE") != "IMAGE":
        ims.media_type = "IMAGE"
    ims.file_format = wanted_format
elif video:
    ims.file_format = "PNG"
    say("NOTE", "The scene renders a video; the frames come back as PNG pictures.")
render.filepath = os.path.join(out_dir, "frame_#######")
render.use_file_extension = True
render.use_overwrite = True
render.use_placeholder = False

# Compositor File Output nodes write into extra_dir, never elsewhere on this computer.
trees = []
for sc in bpy.data.scenes:
    for attr in ("compositing_node_group", "node_tree"):
        tree = getattr(sc, attr, None)
        if tree is not None and tree not in trees:
            trees.append(tree)
for group in bpy.data.node_groups:
    if group.bl_idname == "CompositorNodeTree" and group not in trees:
        trees.append(group)
redirected = 0
for tree in trees:
    for node in tree.nodes:
        if node.bl_idname != "CompositorNodeOutputFile":
            continue
        redirected += 1
        target = os.path.join(extra_dir, "%d" % redirected)
        os.makedirs(target, exist_ok=True)
        if hasattr(node, "directory"):
            node.directory = target + os.sep
        elif hasattr(node, "base_path"):
            node.base_path = target + os.sep
        else:
            node.mute = True
if redirected:
    say("NOTE", "Pictures from the compositor's File Output nodes stay on this computer for now.")

def on_render_pre(sc, *args):
    say("START", sc.frame_current)


def on_render_write(sc, *args):
    path = sc.render.frame_path(frame=sc.frame_current)
    say("FRAME", sc.frame_current, os.path.basename(path))


bpy.app.handlers.render_pre.append(on_render_pre)
bpy.app.handlers.render_write.append(on_render_write)
say("READY")
