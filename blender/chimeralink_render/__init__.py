# SPDX-License-Identifier: MIT
"""ChimeraLink Render: render the frames of a .blend file on your other computers.

A panel in the Output properties and an entry in the Render menu start a render in
ChimeraLink (https://github.com/wo1fs-1fx/chimeraLink) and follow it. Everything
goes through the chimeralink command (cli.py); quitting Blender only stops following
the render, which goes on in ChimeraLink.
"""

import atexit
import os
import textwrap
import threading

import bpy
from bpy.props import EnumProperty, StringProperty
from bpy.types import AddonPreferences, Operator, Panel

from . import cli


class _State:
    """What the add-on knows outside Blender's data. Background threads change it
    under the lock (never Blender's data); the timer redraws the panel."""

    def __init__(self):
        self.lock = threading.Lock()
        self.computers = None  # [cli.Computer], None until listed
        self.listing = False
        self.list_error = ""
        self.unticked = set()  # IDs of the computers the user unticked
        self.starting = False
        self.message = ""  # why the last start or cancel failed
        self.watcher = None  # the cli.Watcher following the job
        self.job = None  # the job's latest RenderJobView (a dict)
        self.job_error = ""  # why following the job ended before it did
        self.dirty = False  # the panel needs drawing again

    def chosen(self):
        """The computers to render on: those that can, unless unticked (None before
        the list was loaded)."""
        if self.computers is None:
            return None
        return [c for c in self.computers if c.enabled and c.id not in self.unticked]


state = _State()


def _prefs(context):
    addon = context.preferences.addons.get(__package__)
    return addon.preferences if addon else None


def _command(context):
    """The chimeralink program (raises cli.CommandError when there is none)."""
    prefs = _prefs(context)
    return cli.find_command(prefs.command if prefs else "")


# ---- background work ----------------------------------------------------------------


def _tick():
    """Timer: takes the watcher's news and redraws; stops once nothing runs."""
    with state.lock:
        changed, state.dirty = state.dirty, False
        watcher = state.watcher
    if watcher is not None:
        news, view, ended, error = watcher.take()
        if news:
            changed = True
            with state.lock:
                if state.watcher is watcher:
                    if view is not None:
                        state.job = view
                    if ended:
                        state.watcher = None
                        state.job_error = error
    if changed:
        _redraw()
    with state.lock:
        busy = state.listing or state.starting or state.watcher is not None or state.dirty
    return 0.5 if busy else None


def _ensure_timer():
    if not bpy.app.timers.is_registered(_tick):
        bpy.app.timers.register(_tick, first_interval=0.2, persistent=True)


def _redraw():
    wm = bpy.context.window_manager
    if wm is None:
        return
    for window in wm.windows:
        for area in window.screen.areas:
            if area.type == "PROPERTIES":
                area.tag_redraw()


def _list_async(command):
    """Lists the computers in a thread."""
    with state.lock:
        if state.listing:
            return
        state.listing = True
        state.list_error = ""

    def work():
        try:
            computers, error = cli.list_computers(command), ""
        except cli.CommandError as e:
            computers, error = None, str(e)
        with state.lock:
            if computers is not None:
                state.computers = computers
            state.list_error = error
            state.listing = False
            state.dirty = True

    threading.Thread(target=work, name="chimeralink-list", daemon=True).start()
    _ensure_timer()


def _start_async(command, path, frames, chosen):
    """Starts the render and follows it, in a thread. chosen None: every computer that
    can render (the list wasn't loaded yet)."""
    with state.lock:
        old, state.watcher = state.watcher, None
        state.starting = True
        state.message = ""
        state.job = None
        state.job_error = ""
    if old is not None:
        old.stop()  # only stops following it: that render goes on in ChimeraLink

    def work():
        try:
            computers = chosen
            if computers is None:
                listed = cli.list_computers(command)
                with state.lock:
                    state.computers = listed
                computers = [c for c in listed if c.enabled]
                if not computers:
                    raise cli.CommandError(
                        "None of your computers can render now: the ChimeraLink panel in the "
                        "Output properties says why."
                    )
            job_id = cli.start_render(command, path, computers, frames)
            watcher = cli.Watcher(command, job_id)
        except (cli.CommandError, OSError) as e:
            with state.lock:
                state.message = str(e) if isinstance(e, cli.CommandError) else "Can't follow the render: %s" % e
                state.starting = False
                state.dirty = True
            return
        with state.lock:
            state.watcher = watcher
            state.job = {"id": job_id, "file": os.path.basename(path), "state": "preparing"}
            state.starting = False
            state.dirty = True

    threading.Thread(target=work, name="chimeralink-start", daemon=True).start()
    _ensure_timer()


def _stop_watching():
    with state.lock:
        watcher, state.watcher = state.watcher, None
    if watcher is not None:
        watcher.stop()


# ---- checks before a render ---------------------------------------------------------


def frames_label(scene, which):
    if which == "CURRENT":
        return "Frame %d" % scene.frame_current
    text = "Frames %d–%d" % (scene.frame_start, scene.frame_end)
    if scene.frame_start == scene.frame_end:
        text = "Frame %d" % scene.frame_start
    elif scene.frame_step > 1:
        text += " (step %d)" % scene.frame_step
    return text


def frames_arg(scene, which):
    """The --frames value of the scene's frames or the current one."""
    if which == "CURRENT":
        return str(scene.frame_current)
    return cli.frames_of(scene.frame_start, scene.frame_end, scene.frame_step)


def check_render(context):
    """Why the file can't be rendered on other computers now ("" when it can)."""
    if not bpy.data.filepath:
        return "Save the file first."
    scene = context.scene
    which = context.window_manager.chimeralink_frames
    first = scene.frame_current if which == "CURRENT" else scene.frame_start
    if first < 0:
        return "ChimeraLink renders frames from 0 up, not frame %d." % first
    return ""


def unbaked_simulations(scene):
    """The simulations that may come out different on each computer: each computer
    simulates its own frames unless the cache is baked into the .blend file."""
    found = []

    def cache(name, point_cache):
        if point_cache is not None and (not point_cache.is_baked or point_cache.use_disk_cache or point_cache.use_external):
            found.append(name)

    world = scene.rigidbody_world
    if world is not None and world.enabled and world.collection is not None:
        cache("Rigid Body World", world.point_cache)
    for ob in scene.objects:
        for mod in ob.modifiers:
            if not mod.show_render:
                continue
            if mod.type in {"CLOTH", "SOFT_BODY"}:
                cache("%s (%s)" % (ob.name, mod.name), mod.point_cache)
            elif mod.type == "DYNAMIC_PAINT" and mod.ui_type == "CANVAS" and mod.canvas_settings is not None:
                for surface in mod.canvas_settings.canvas_surfaces:
                    cache("%s (%s)" % (ob.name, surface.name), surface.point_cache)
            elif mod.type == "FLUID" and mod.fluid_type == "DOMAIN":
                found.append("%s (%s)" % (ob.name, mod.name))  # its cache is a folder of files
        for psys in ob.particle_systems:
            settings = psys.settings
            if settings is None:
                continue
            if (settings.type == "EMITTER" and settings.physics_type != "NO") or (
                settings.type == "HAIR" and psys.use_hair_dynamics
            ):
                cache("%s (%s)" % (ob.name, psys.name), psys.point_cache)
    return found


# ---- operators ----------------------------------------------------------------------


class CHIMERALINK_OT_render(Operator):
    bl_idname = "chimeralink.render"
    bl_label = "Render on My Computers"
    bl_description = (
        "Save the file and render its frames in ChimeraLink, on the computers ticked in "
        "the ChimeraLink panel of the Output properties"
    )
    bl_options = {"REGISTER"}

    @classmethod
    def poll(cls, context):
        with state.lock:
            starting, chosen = state.starting, state.chosen()
        if starting:
            cls.poll_message_set("A render is starting.")
            return False
        if chosen == []:
            cls.poll_message_set("Tick a computer that can render in the ChimeraLink panel (Output properties).")
            return False
        return True

    def invoke(self, context, event):
        problem = check_render(context)
        if problem:
            self.report({"ERROR"}, problem)
            return {"CANCELLED"}
        sims = unbaked_simulations(context.scene)
        if sims:
            names = ", ".join(sims[:3]) + (", …" if len(sims) > 3 else "")
            return context.window_manager.invoke_confirm(
                self,
                event,
                title="Simulations Aren't Baked",
                message="Each computer would simulate its own frames, so they may not match: %s." % names,
                confirm_text="Render Anyway",
                icon="WARNING",
            )
        return self.execute(context)

    def execute(self, context):
        problem = check_render(context)
        if problem:
            self.report({"ERROR"}, problem)
            return {"CANCELLED"}
        try:
            command = _command(context)
        except cli.CommandError as e:
            self.report({"ERROR"}, str(e))
            return {"CANCELLED"}
        with state.lock:
            chosen = state.chosen()
        if chosen == []:
            self.report({"ERROR"}, "Tick a computer that can render in the ChimeraLink panel (Output properties).")
            return {"CANCELLED"}
        if bpy.data.is_dirty:
            try:
                saved = "FINISHED" in bpy.ops.wm.save_mainfile()
            except RuntimeError as e:
                self.report({"ERROR"}, "Couldn't save the file: %s" % e)
                return {"CANCELLED"}
            if not saved:
                self.report({"ERROR"}, "Couldn't save the file.")
                return {"CANCELLED"}
        scene = context.scene
        frames = frames_arg(scene, context.window_manager.chimeralink_frames)
        _start_async(command, bpy.data.filepath, frames, chosen)
        self.report({"INFO"}, "Starting the render in ChimeraLink.")
        return {"FINISHED"}


class CHIMERALINK_OT_refresh(Operator):
    bl_idname = "chimeralink.refresh"
    bl_label = "Refresh"
    bl_description = "Find your computers again and ask what each renders with"
    bl_options = {"INTERNAL"}

    def execute(self, context):
        try:
            _list_async(_command(context))
        except cli.CommandError as e:
            self.report({"ERROR"}, str(e))
            return {"CANCELLED"}
        return {"FINISHED"}


class CHIMERALINK_OT_toggle(Operator):
    bl_idname = "chimeralink.toggle_computer"
    bl_label = "Tick Computer"
    bl_description = "Tick or untick this computer for the next render"
    bl_options = {"INTERNAL"}

    computer_id: StringProperty(options={"HIDDEN", "SKIP_SAVE"})

    def execute(self, context):
        with state.lock:
            if self.computer_id in state.unticked:
                state.unticked.discard(self.computer_id)
            else:
                state.unticked.add(self.computer_id)
        _redraw()
        return {"FINISHED"}


class CHIMERALINK_OT_cancel(Operator):
    bl_idname = "chimeralink.cancel"
    bl_label = "Cancel Render"
    bl_description = "Stop the render on every computer"
    bl_options = {"INTERNAL"}

    def execute(self, context):
        with state.lock:
            job = state.job
        if not job or job.get("state") in cli.FINAL_STATES:
            return {"CANCELLED"}
        try:
            cli.cancel_render(_command(context), job["id"])
        except cli.CommandError as e:
            self.report({"ERROR"}, str(e))
            return {"CANCELLED"}
        return {"FINISHED"}


class CHIMERALINK_OT_show_frames(Operator):
    bl_idname = "chimeralink.show_frames"
    bl_label = "Show Frames"
    bl_description = "Open the folder the frames are saved in"
    bl_options = {"INTERNAL"}

    def execute(self, context):
        with state.lock:
            folder = (state.job or {}).get("out_dir")
        if not isinstance(folder, str) or not os.path.isdir(folder):
            self.report({"ERROR"}, "No frames have arrived yet.")
            return {"CANCELLED"}
        return bpy.ops.wm.path_open(filepath=folder)


class CHIMERALINK_OT_open_app(Operator):
    bl_idname = "chimeralink.open_app"
    bl_label = "Open ChimeraLink"
    bl_description = "Show ChimeraLink's window (starting the app when it isn't running)"
    bl_options = {"INTERNAL"}

    def execute(self, context):
        try:
            cli.open_app(_command(context))
        except cli.CommandError as e:
            self.report({"ERROR"}, str(e))
            return {"CANCELLED"}
        return {"FINISHED"}


# ---- panel, menu and preferences ----------------------------------------------------


def _wrapped(layout, context, text, icon="NONE"):
    """A label that wraps to the panel's width."""
    region = getattr(context, "region", None)
    width = 60
    if region is not None and region.width > 0:
        width = max(20, int(region.width / (7 * context.preferences.system.ui_scale)) - 4)
    col = layout.column(align=True)
    for i, line in enumerate(textwrap.wrap(text, width) or [""]):
        col.label(text=line, icon=icon if i == 0 else ("BLANK1" if icon != "NONE" else "NONE"))


class CHIMERALINK_PT_render(Panel):
    bl_label = "ChimeraLink"
    bl_space_type = "PROPERTIES"
    bl_region_type = "WINDOW"
    bl_context = "output"

    def draw(self, context):
        layout = self.layout
        try:
            command = _command(context)
        except cli.CommandError as e:
            _wrapped(layout, context, str(e), "ERROR")
            return
        with state.lock:
            computers = state.computers
            listing, list_error = state.listing, state.list_error
            unticked = set(state.unticked)
            starting, message = state.starting, state.message
            job, job_error = state.job, state.job_error
        if computers is None and not listing and not list_error:
            _list_async(command)  # the first time the panel shows
            listing = True

        row = layout.row()
        row.label(text="Computers")
        sub = row.row(align=True)
        sub.operator("chimeralink.open_app", text="", icon="WINDOW")
        refresh = sub.row(align=True)
        refresh.enabled = not listing
        refresh.operator("chimeralink.refresh", text="", icon="FILE_REFRESH")
        if listing and computers is None:
            layout.label(text="Looking for your computers…")
        if list_error:
            _wrapped(layout, context, list_error, "ERROR")
        col = layout.column(align=True)
        for c in computers or []:
            ticked = c.enabled and c.id not in unticked
            row = col.row(align=True)
            row.enabled = c.enabled
            name = c.name + (" (this computer)" if c.here else "")
            op = row.operator(
                "chimeralink.toggle_computer",
                text=name,
                icon="CHECKBOX_HLT" if ticked else "CHECKBOX_DEHLT",
                emboss=False,
            )
            op.computer_id = c.id
            detail = col.row()
            detail.enabled = c.enabled
            _wrapped(detail, context, c.detail(), "BLANK1")

        layout.separator()
        wm = context.window_manager
        layout.row().prop(wm, "chimeralink_frames", expand=True)
        layout.label(text=frames_label(context.scene, wm.chimeralink_frames))
        row = layout.row()
        row.scale_y = 1.4
        row.operator("chimeralink.render", icon="RENDER_ANIMATION")
        if starting:
            layout.label(text="Starting the render…", icon="SORTTIME")
        if message:
            _wrapped(layout, context, message, "ERROR")
        if job:
            self.draw_job(context, job, job_error)

    def draw_job(self, context, job, job_error):
        box = self.layout.box()
        box.label(text=cli.clean_text(job.get("file"), 120) or "The render", icon="RENDER_ANIMATION")
        headline, fraction, lanes, notes = cli.job_summary(job)
        if fraction is not None:
            box.progress(factor=fraction, type="BAR", text=headline)
        else:
            _wrapped(box, context, headline)
        for line in lanes:
            _wrapped(box, context, line)
        for note in notes:
            _wrapped(box, context, note, "INFO")
        if job_error:
            _wrapped(box, context, job_error, "ERROR")
        row = box.row()
        if job.get("state") not in cli.FINAL_STATES:
            row.operator("chimeralink.cancel", icon="CANCEL")
        folder = job.get("out_dir")
        if isinstance(folder, str) and folder and os.path.isdir(folder):
            row.operator("chimeralink.show_frames", icon="FILE_FOLDER")


def draw_render_menu(self, context):
    self.layout.separator()
    self.layout.operator("chimeralink.render", icon="RENDER_ANIMATION")


class ChimeraLinkPreferences(AddonPreferences):
    bl_idname = __package__

    command: StringProperty(
        name="chimeralink Command",
        subtype="FILE_PATH",
        description=(
            "The chimeralink program. Leave it empty to find it on the PATH, in ~/.local/bin "
            "or in ChimeraLink.app"
        ),
    )

    def draw(self, context):
        layout = self.layout
        layout.prop(self, "command")
        try:
            layout.label(text="Uses " + cli.find_command(self.command), icon="CHECKMARK")
        except cli.CommandError as e:
            _wrapped(layout, context, str(e), "ERROR")


CLASSES = (
    ChimeraLinkPreferences,
    CHIMERALINK_OT_render,
    CHIMERALINK_OT_refresh,
    CHIMERALINK_OT_toggle,
    CHIMERALINK_OT_cancel,
    CHIMERALINK_OT_show_frames,
    CHIMERALINK_OT_open_app,
    CHIMERALINK_PT_render,
)


def register():
    for cls in CLASSES:
        bpy.utils.register_class(cls)
    bpy.types.WindowManager.chimeralink_frames = EnumProperty(
        name="Frames",
        items=(
            ("SCENE", "Scene Frames", "Render the scene's frame range"),
            ("CURRENT", "Current Frame", "Render only the frame shown now"),
        ),
        default="SCENE",
    )
    bpy.types.TOPBAR_MT_render.append(draw_render_menu)
    atexit.register(_stop_watching)


def unregister():
    atexit.unregister(_stop_watching)
    _stop_watching()
    if bpy.app.timers.is_registered(_tick):
        bpy.app.timers.unregister(_tick)
    bpy.types.TOPBAR_MT_render.remove(draw_render_menu)
    del bpy.types.WindowManager.chimeralink_frames
    for cls in reversed(CLASSES):
        bpy.utils.unregister_class(cls)
