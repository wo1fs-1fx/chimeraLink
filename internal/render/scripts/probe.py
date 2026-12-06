# ChimeraLink: list the GPUs Cycles can render with (docs/SPEC.md §9.2).
# Run as: blender -b -Y --factory-startup --python probe.py
# Prints one line: CHIMERALINK DEVICES <JSON list of "name with kind">.
import json

import bpy

KINDS = (("OPTIX", "OptiX"), ("CUDA", "CUDA"), ("HIP", "HIP"), ("ONEAPI", "oneAPI"), ("METAL", "Metal"))

found = []
try:
    prefs = bpy.context.preferences.addons["cycles"].preferences
except (KeyError, AttributeError):
    prefs = None
if prefs is not None:
    for kind, label in KINDS:
        try:
            prefs.compute_device_type = kind
        except TypeError:
            continue  # this Blender doesn't know the kind
        try:
            prefs.get_devices()
        except Exception:
            continue
        names = [d.name for d in prefs.devices if d.type == kind]
        if names:
            found = ["%s with %s" % (name, label) for name in names]
            break
print("CHIMERALINK DEVICES " + json.dumps(found), flush=True)
