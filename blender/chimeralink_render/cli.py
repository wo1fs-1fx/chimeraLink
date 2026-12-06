# SPDX-License-Identifier: MIT
"""Runs the chimeralink command for the add-on and reads what it prints.

Nothing here imports Blender, so it is tested with plain Python
(blender/tests/test_cli.py). The add-on talks to ChimeraLink only through the
command: Blender never sees the app's token.
"""

import json
import os
import shutil
import subprocess
import sys
import threading

# Where ChimeraLink puts the command when it isn't on the PATH (Blender started from
# the Dock or a desktop launcher often has a short one).
USUAL_PLACES = (
    "~/.local/bin/chimeralink",
    "/Applications/ChimeraLink.app/Contents/MacOS/chimeralink-core",
    "~/Applications/ChimeraLink.app/Contents/MacOS/chimeralink-core",
)

FINAL_STATES = ("done", "failed", "cancelled")

STATE_LABELS = {
    "preparing": "Preparing",
    "sending": "Sending the file",
    "rendering": "Rendering",
    "done": "Done",
    "failed": "Failed",
    "cancelled": "Cancelled",
}

# How long a command may take: listing waits for every computer to answer (up to 20 s
# each, all at once), starting may wait for a computer to be found on the network.
LIST_TIMEOUT = 90
START_TIMEOUT = 120
CANCEL_TIMEOUT = 30


class CommandError(Exception):
    """The chimeralink command couldn't run or failed; str() is its message."""


def find_command(preferred=""):
    """Returns the chimeralink program to run.

    preferred is the path set in the add-on's preferences ("" to look for it)."""
    if preferred:
        path = os.path.abspath(os.path.expanduser(preferred))
        if not _is_program(path):
            raise CommandError(
                "There's no chimeralink program at %s: fix the path in the add-on's preferences." % path
            )
        return path
    found = shutil.which("chimeralink")
    if found:
        return found
    for place in USUAL_PLACES:
        path = os.path.expanduser(place)
        if _is_program(path):
            return path
    raise CommandError(
        "Can't find ChimeraLink. Install it, or set where its chimeralink command is "
        "in the add-on's preferences."
    )


def _is_program(path):
    return os.path.isfile(path) and os.access(path, os.X_OK)


def _hidden_window():
    """Popen options that keep a console window from flashing up on Windows."""
    if sys.platform == "win32":
        return {"creationflags": subprocess.CREATE_NO_WINDOW}
    return {}


def run(command, args, timeout):
    """Runs the command with args and returns its standard output.

    Raises CommandError with the command's own message when it fails."""
    try:
        proc = subprocess.run(
            [command] + list(args),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            timeout=timeout,
            **_hidden_window(),
        )
    except subprocess.TimeoutExpired:
        raise CommandError("ChimeraLink didn't answer in time.") from None
    except OSError as e:
        raise CommandError("Can't run %s: %s" % (command, e.strerror or e)) from None
    if proc.returncode != 0:
        raise CommandError(error_message(proc.stderr.decode("utf-8", "replace"), proc.returncode))
    return proc.stdout.decode("utf-8", "replace")


def error_message(stderr, code):
    """The command's own message, from what it printed on standard error."""
    lines = [line.strip() for line in stderr.splitlines() if line.strip()]
    prefix = "chimeralink: "
    own = [line[len(prefix):] for line in lines if line.startswith(prefix)]
    text = own[-1] if own else (lines[-1] if lines else "")
    if not text:
        return "chimeralink stopped with exit code %d." % code
    return sentence(text)


def sentence(text):
    """text with a capital first letter and a full stop at the end."""
    text = text.strip()
    if not text:
        return text
    text = text[0].upper() + text[1:]
    if text[-1].isalnum() or text[-1] in "\"')":
        text += "."
    return text


def _json(text):
    try:
        return json.loads(text)
    except ValueError:
        raise CommandError("ChimeraLink answered something this add-on doesn't understand.") from None


class Computer:
    """A computer a render can use (one entry of "chimeralink render --list --json")."""

    __slots__ = ("id", "name", "here", "enabled", "reason", "blender", "devices", "busy")

    def __init__(self, id, name, here=False, enabled=False, reason="", blender="", devices=(), busy=False):
        self.id = id
        self.name = name
        self.here = here
        self.enabled = enabled
        self.reason = reason
        self.blender = blender
        self.devices = list(devices)
        self.busy = busy

    def detail(self):
        """What it renders with, or why it can't: "Blender 5.2.5 · NVIDIA … (OptiX)"."""
        if not self.enabled:
            return self.reason or "It can't render."
        parts = []
        if self.blender:
            parts.append("Blender " + self.blender)
        parts.append(", ".join(self.devices) if self.devices else "CPU")
        if self.busy:
            parts.append("rendering now")
        return " · ".join(parts)


def parse_computers(text):
    """The computers of "render --list --json", this one first."""
    data = _json(text)
    if not isinstance(data, list):
        raise CommandError("ChimeraLink answered something this add-on doesn't understand.")
    out = []
    for c in data:
        if not isinstance(c, dict) or not isinstance(c.get("id"), str) or not c["id"]:
            continue
        blenders = c.get("blenders") if isinstance(c.get("blenders"), list) else []
        version = ""
        if blenders and isinstance(blenders[0], dict) and isinstance(blenders[0].get("version"), str):
            version = blenders[0]["version"]
        devices = c.get("devices") if isinstance(c.get("devices"), list) else []
        out.append(
            Computer(
                id=c["id"],
                name=clean_text(c.get("name")) or "A computer",
                here=c.get("self") is True,
                enabled=c.get("enabled") is True,
                reason=clean_text(c.get("reason")),
                blender=clean_text(version),
                devices=[clean_text(d) for d in devices if isinstance(d, str)],
                busy=c.get("busy") is True,
            )
        )
    out.sort(key=lambda c: (not c.here, c.name.lower()))
    return out


def clean_text(value, limit=300):
    """A string from the command for a label: no control or bidi characters, at most
    limit long ("" for anything else)."""
    if not isinstance(value, str):
        return ""
    clean = "".join(ch for ch in value if ch.isprintable())
    return clean[:limit]


def list_computers(command):
    """The computers a render can use (this one first)."""
    return parse_computers(run(command, ["render", "--list", "--json"], LIST_TIMEOUT))


def frames_of(start, end, step=1):
    """The --frames value for a frame range: "1-250", "1-250x2" or "7"."""
    if start == end:
        return str(start)
    text = "%d-%d" % (start, end)
    if step > 1:
        text += "x%d" % step
    return text


def start_render(command, path, computers, frames=""):
    """Starts rendering the .blend file at path in ChimeraLink and returns the job ID.

    computers are the Computer entries to render on (this one renders when it is among
    them); frames is a --frames value ("" for the scene's)."""
    args = ["render", "--detach", "--json"]
    for c in computers:
        if c.here:
            args.append("--here")
        else:
            args += ["--on", c.id]
    if frames:
        args += ["--frames", frames]
    args.append(path)
    out = run(command, args, START_TIMEOUT)
    for line in reversed(out.splitlines()):
        if line.strip():
            data = _json(line)
            if isinstance(data, dict) and isinstance(data.get("job_id"), str) and data["job_id"]:
                return data["job_id"]
            break
    raise CommandError("ChimeraLink didn't say which render it started.")


def cancel_render(command, job_id):
    """Cancels the render job on every computer."""
    run(command, ["render", "--cancel", job_id], CANCEL_TIMEOUT)


def open_app(command):
    """Shows ChimeraLink's window, starting the app when it isn't running.

    The app may go on running after this returns, so it is started on its own: it
    doesn't stop when Blender quits."""
    options = {}
    if sys.platform == "win32":
        options["creationflags"] = subprocess.DETACHED_PROCESS | subprocess.CREATE_NEW_PROCESS_GROUP
    else:
        options["start_new_session"] = True
    try:
        subprocess.Popen(
            [command],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            close_fds=True,
            **options,
        )
    except OSError as e:
        raise CommandError("Can't run %s: %s" % (command, e.strerror or e)) from None


class Watcher:
    """Follows a render job with "chimeralink render --watch JOB --json".

    A thread reads the job's updates; take() returns what changed since the last
    call. Stopping a watcher only stops watching: the render goes on in ChimeraLink."""

    def __init__(self, command, job_id):
        self.job_id = job_id
        self._lock = threading.Lock()
        self._view = None
        self._ended = False
        self._error = ""
        self._changed = True
        self._stopped = False
        self._stderr = []
        self._proc = subprocess.Popen(
            [command, "render", "--watch", job_id, "--json"],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            **_hidden_window(),
        )
        self._err_thread = threading.Thread(target=self._read_errors, name="chimeralink-watch-err", daemon=True)
        self._err_thread.start()
        self._thread = threading.Thread(target=self._read, name="chimeralink-watch", daemon=True)
        self._thread.start()

    def _read_errors(self):
        with self._proc.stderr:
            for raw in self._proc.stderr:
                if len(self._stderr) < 200:
                    self._stderr.append(raw.decode("utf-8", "replace"))

    def _read(self):
        with self._proc.stdout:
            for raw in self._proc.stdout:
                try:
                    view = json.loads(raw.decode("utf-8", "replace"))
                except ValueError:
                    continue
                if isinstance(view, dict) and view.get("id") == self.job_id:
                    with self._lock:
                        self._view = view
                        self._changed = True
        code = self._proc.wait()
        self._err_thread.join(5)
        with self._lock:
            self._ended = True
            self._changed = True
            final = self._view is not None and self._view.get("state") in FINAL_STATES
            if not final and not self._stopped:
                self._error = error_message("".join(self._stderr), code)

    def take(self):
        """Returns (changed, view, ended, error): the latest RenderJobView (a dict, or
        None before the first), whether watching ended, and why when it ended before
        the render did."""
        with self._lock:
            changed, self._changed = self._changed, False
            return changed, self._view, self._ended, self._error

    def stop(self):
        """Stops watching (the render goes on)."""
        with self._lock:
            self._stopped = True
        if self._proc.poll() is None:
            self._proc.terminate()
            try:
                self._proc.wait(5)
            except subprocess.TimeoutExpired:
                self._proc.kill()

    def wait(self, timeout=None):
        """Waits for watching to end; True when it did."""
        self._thread.join(timeout)
        return not self._thread.is_alive()


def _count(n, one, many):
    return "%d %s" % (n, one if n == 1 else many)


def _int(value):
    return value if isinstance(value, int) and not isinstance(value, bool) else 0


def _num(value):
    return float(value) if isinstance(value, (int, float)) and not isinstance(value, bool) else 0.0


def job_summary(view):
    """What a RenderJobView says, for the panel.

    Returns (headline, fraction or None for no progress bar, the lanes' lines, the
    notes): headline is like "Rendering · 42 of 250 frames saved"."""
    state = view.get("state")
    label = STATE_LABELS.get(state, "Rendering")
    total = _int(view.get("frames_total"))
    saved = _int(view.get("frames_saved"))
    lanes = [lane for lane in view.get("lanes") or [] if isinstance(lane, dict)]
    fraction = None
    headline = label
    if state == "failed":
        headline = "Failed: " + (sentence(clean_text(view.get("reason"), 600)) or "The render stopped.")
    elif state == "sending":
        size = _int(view.get("bytes_total"))
        remote = [lane for lane in lanes if not lane.get("here")]
        if size > 0 and remote:
            sent = sum(min(_int(lane.get("bytes_sent")), size) for lane in remote)
            fraction = sent / (size * len(remote))
    elif total and state in ("rendering", "done", "cancelled"):
        headline = "%s · %d of %d frames saved" % (label, saved, total)
        fraction = saved / total
    final = state in FINAL_STATES
    lines = []
    for lane in lanes:
        name = clean_text(lane.get("name"), 64) or "A computer"
        if lane.get("here"):
            name += " (this computer)"
        bits = []
        reason = sentence(clean_text(lane.get("reason")))
        # A lane that a cancel stopped didn't fail: it shows its frames.
        if lane.get("state") == "failed" and (reason or state != "cancelled"):
            bits.append(reason or "Stopped.")
        else:
            bits.append(_count(_int(lane.get("frames_saved")), "frame", "frames"))
            current = lane.get("current_frame")
            if lane.get("state") == "rendering" and isinstance(current, int) and not isinstance(current, bool):
                progress = _num(lane.get("frame_progress"))
                bits.append(
                    "rendering frame %d%s" % (current, " (%d%%)" % round(progress * 100) if progress > 0 else "")
                )
            elif lane.get("state") == "sending":
                bits.append("getting the file")
            elif lane.get("state") == "starting":
                bits.append("starting")
            elif lane.get("state") == "idle" and not final:
                bits.append("waiting for frames")
        lines.append("%s: %s" % (name, " · ".join(bits)))
    notes = [clean_text(n, 600) for n in view.get("notes") or [] if isinstance(n, str)]
    return headline, fraction, lines, notes
