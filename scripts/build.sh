#!/usr/bin/env bash
#
# build.sh - build the ChimeraLink release artifacts.
#
#   scripts/build.sh [--skip-tests] [--version X] [--no-mac] [--with-windows]
#                    [--out DIR] [--dry-run]
#
# Output (DIR, default <repo>/dist):
#   ChimeraLink.app,                     macOS app, universal (Apple silicon + Intel); it
#   ChimeraLink-macOS.zip                carries the Linux builds for "Get ChimeraLink on
#                                        another device"
#   chimeralink-linux-x64                Linux x86-64 (e.g. an Ubuntu laptop)
#   chimeralink-linux-arm64              Linux ARM64
#   chimeralink-blender.zip              the Blender add-on (Blender 4.2 or later) that
#                                        starts renders from inside Blender
#   install-macos.sh, install-linux.sh
#   LICENSE, THIRD_PARTY_NOTICES.md      ChimeraLink's license and the licenses of the
#                                        third-party software in the builds
#   SHA256SUMS.txt                       checksums of the files above
#   ChimeraLink-Windows-x64.exe          only with --with-windows (untested); the Mac app
#                                        then carries it too
#
# Runs from any directory and works with the bash 3.2 that ships with macOS.
# Set GO=/path/to/go to use a specific Go toolchain.

# Started as "sh build.sh" (dash, zsh, ...)? Re-run with bash.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi

set -Eeuo pipefail

readonly RSRC_MODULE="github.com/akavel/rsrc@v0.10.2"
readonly SYSO="cmd/chimeralink/rsrc_windows_amd64.syso"
readonly WIN_MANIFEST="scripts/windows/chimeralink.exe.manifest"
readonly ICON_ICO="assets/icons/chimeralink.ico"
readonly ICON_ICNS="assets/icons/AppIcon.icns"
readonly MAKE_ICONS="scripts/make-icons.swift"
readonly MAC_APP_SCRIPT="scripts/build-macos-app.sh"
readonly VERSION_PKG="chimeralink/internal/version"
# Shipped next to the builds and inside the Mac app (the licenses of ChimeraLink and of
# the third-party code in the binaries ask for their notices to go along).
readonly NOTICE_FILES="LICENSE THIRD_PARTY_NOTICES.md"

# A user's CDPATH would make "cd" print paths into $(...) results.
unset CDPATH
CALLER_PWD=$PWD
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
cd "$ROOT"
readonly CALLER_PWD ROOT
readonly BUILD_DIR="$ROOT/build"

GO=${GO:-go}
# The host build/test steps must not inherit a cross-compilation target.
unset GOOS GOARCH

# ---------------------------------------------------------------------------
# Output helpers
# ---------------------------------------------------------------------------

if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
	C_BOLD=$'\033[1m' C_DIM=$'\033[2m' C_RED=$'\033[31m' C_YELLOW=$'\033[33m'
	C_BLUE=$'\033[34m' C_GREEN=$'\033[32m' C_RESET=$'\033[0m'
else
	C_BOLD='' C_DIM='' C_RED='' C_YELLOW='' C_BLUE='' C_GREEN='' C_RESET=''
fi

WARNINGS=0
CURRENT_STEP="start-up"
CURRENT_CMD=""

step() {
	CURRENT_STEP=$*
	printf '\n%s==>%s %s%s%s\n' "$C_BLUE" "$C_RESET" "$C_BOLD" "$*" "$C_RESET"
}
info() { printf '    %s\n' "$*"; }
warn() {
	printf '%swarning:%s %s\n' "$C_YELLOW" "$C_RESET" "$*" >&2
	WARNINGS=$((WARNINGS + 1))
}
die() {
	printf '%serror:%s %s\n' "$C_RED" "$C_RESET" "$*" >&2
	exit 1
}

# shell_quote ARG... prints the arguments as one copy-pastable shell command line.
shell_quote() {
	# Pattern and replacement live in variables: bash 3.2 does not remove quotes
	# from a literal replacement in ${var//pattern/replacement}.
	local out='' arg sq="'" esc="'\\''"
	for arg in "$@"; do
		case $arg in
		'' | *[!A-Za-z0-9_./:=@%+,-]*)
			arg=${arg//$sq/$esc}
			arg="'$arg'"
			;;
		esac
		out="$out $arg"
	done
	printf '%s' "${out# }"
}

# run CMD [ARG...] echoes a command and runs it (only echoes it with --dry-run).
run() {
	CURRENT_CMD=$(shell_quote "$@")
	printf '    %s$ %s%s\n' "$C_DIM" "$CURRENT_CMD" "$C_RESET"
	if [ "$DRY_RUN" = 1 ]; then
		return 0
	fi
	"$@"
}

# rel PATH prints PATH relative to the repository root when it is inside it.
rel() {
	case $1 in
	"$ROOT"/*) printf '%s' "${1#"$ROOT"/}" ;;
	*) printf '%s' "$1" ;;
	esac
}

# on_error STATUS LINE COMMAND reports which step and command failed.
on_error() {
	local cmd=$3 where=" (scripts/build.sh line $2)"
	# A failure inside run() shows up as its "$@" (and bash 3.2 reports the line of
	# the function, not of the command): name the real command instead.
	if [ "$cmd" = '"$@"' ] && [ -n "$CURRENT_CMD" ]; then
		cmd=$CURRENT_CMD
		where=""
	fi
	printf '\n%serror:%s build failed (exit %s) during "%s"%s:\n    %s\n' \
		"$C_RED" "$C_RESET" "$1" "$CURRENT_STEP" "$where" "$cmd" >&2
}
trap 'on_error $? $LINENO "$BASH_COMMAND"' ERR

RSRC_TMP=""
cleanup() {
	if [ -n "$RSRC_TMP" ]; then
		rm -f "$RSRC_TMP"
	fi
}
trap cleanup EXIT

usage() {
	cat <<'EOF'
Usage: scripts/build.sh [options]

Builds ChimeraLink for macOS (universal app) and Linux (x86-64 and ARM64). The Mac
app carries the Linux builds, so it can hand them out to your other computers
("Get ChimeraLink on another device"). Windows is built only on request.

Options:
  --skip-tests     don't run "go vet ./..." and "go test ./..." first
  --version X      version to stamp into the binaries (default: contents of VERSION)
  --no-mac         skip the macOS app (for building on Linux, or Linux only)
  --with-windows   also build ChimeraLink-Windows-x64.exe (untested) and add it to
                   the Mac app
  --out DIR        output directory (default: <repo>/dist; relative paths are
                   resolved against the current directory)
  --dry-run, -n    print the commands without running them
  -h, --help       show this help

Environment:
  GO               Go command to use (default: go)
  NO_COLOR         disable coloured output

Needs Go 1.27.4 or newer, and for the macOS app the Xcode Command Line Tools
(xcode-select --install). The first build may download the Go modules ChimeraLink
uses; --with-windows also downloads the small rsrc tool that embeds the Windows
icon and manifest.
EOF
}

# ---------------------------------------------------------------------------
# Configuration
# ---------------------------------------------------------------------------

SKIP_TESTS=0
NO_MAC=0
WITH_WINDOWS=0
DRY_RUN=0
VERSION_ARG=""
OUT_ARG=""

parse_args() {
	while [ $# -gt 0 ]; do
		case $1 in
		--skip-tests) SKIP_TESTS=1 ;;
		--no-mac) NO_MAC=1 ;;
		--with-windows) WITH_WINDOWS=1 ;;
		--dry-run | -n) DRY_RUN=1 ;;
		--version)
			[ $# -ge 2 ] || die "--version needs a value, e.g. --version 1.2.3"
			VERSION_ARG=$2
			shift
			;;
		--version=*) VERSION_ARG=${1#*=} ;;
		--out)
			[ $# -ge 2 ] || die "--out needs a directory"
			OUT_ARG=$2
			shift
			;;
		--out=*) OUT_ARG=${1#*=} ;;
		-h | --help)
			usage
			exit 0
			;;
		*) die "unknown option: $1 (see scripts/build.sh --help)" ;;
		esac
		shift
	done
}

# resolve_version sets V from --version or the VERSION file and validates it, so
# it is safe inside -ldflags and file names.
resolve_version() {
	if [ -n "$VERSION_ARG" ]; then
		V=$VERSION_ARG
	elif [ -f VERSION ]; then
		V=$(tr -d ' \t\r\n' <VERSION)
	else
		die "no VERSION file in $ROOT; pass --version X"
	fi
	case $V in
	'' | [!0-9A-Za-z]* | *[!0-9A-Za-z.+_-]*)
		die "invalid version '$V' (use something like 1.2.3 or 1.2.3-beta.1)"
		;;
	esac
}

# in_git_repo reports whether ROOT is inside a git checkout, without running git
# (on a Mac without the Command Line Tools /usr/bin/git only opens an installer).
in_git_repo() {
	local d=$ROOT
	while :; do
		if [ -e "$d/.git" ]; then
			return 0
		fi
		if [ "$d" = / ]; then
			return 1
		fi
		d=$(dirname "$d")
	done
}

resolve_commit() {
	COMMIT=""
	if in_git_repo && command -v git >/dev/null 2>&1; then
		COMMIT=$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || true)
	fi
}

resolve_out() {
	OUT=${OUT_ARG:-$ROOT/dist}
	case $OUT in
	/*) ;;
	*) OUT=$CALLER_PWD/$OUT ;;
	esac
	if [ "$DRY_RUN" = 0 ]; then
		mkdir -p "$OUT" || die "cannot create output directory $OUT"
		OUT=$(cd "$OUT" && pwd -P)
	fi
}

# ---------------------------------------------------------------------------
# Steps
# ---------------------------------------------------------------------------

# require TOOL HINT fails (or, with --dry-run, warns) when TOOL is not installed.
require() {
	if command -v "$1" >/dev/null 2>&1; then
		return 0
	fi
	if [ "$DRY_RUN" = 1 ]; then
		warn "$1 not found - $2"
		return 0
	fi
	die "$1 not found - $2"
}

# require_file FILE HINT fails (or warns with --dry-run) when FILE is missing.
require_file() {
	if [ -f "$1" ]; then
		return 0
	fi
	if [ "$DRY_RUN" = 1 ]; then
		warn "$1 is missing - $2"
		return 0
	fi
	die "$1 is missing - $2"
}

preflight() {
	step "Checking tools"
	HOST_OS=$(uname -s)
	require "$GO" "install Go 1.27.4 or newer from https://go.dev/dl/ (or: brew install go)"
	if command -v "$GO" >/dev/null 2>&1; then
		info "$("$GO" version)"
		HOST_GOOS=$("$GO" env GOHOSTOS)
		HOST_GOARCH=$("$GO" env GOHOSTARCH)
	else
		HOST_GOOS=unknown HOST_GOARCH=unknown
	fi

	if [ "$NO_MAC" = 0 ]; then
		if [ "$HOST_OS" != Darwin ]; then
			die "the macOS app can only be built on a Mac; use --no-mac to build just the Linux versions"
		fi
		if ! xcode-select -p >/dev/null 2>&1; then
			if [ "$DRY_RUN" = 1 ]; then
				warn "Xcode Command Line Tools not installed - run: xcode-select --install"
			else
				die "Xcode Command Line Tools not installed - run: xcode-select --install (or use --no-mac)"
			fi
		fi
		local tool
		for tool in swiftc lipo codesign iconutil ditto; do
			require "$tool" "install the Xcode Command Line Tools: xcode-select --install (or use --no-mac)"
		done
		require_file "$MAC_APP_SCRIPT" "it builds ChimeraLink.app (or use --no-mac)"
	fi

	if command -v shasum >/dev/null 2>&1; then
		SHA_CMD=(shasum -a 256)
	elif command -v sha256sum >/dev/null 2>&1; then
		SHA_CMD=(sha256sum)
	elif [ "$DRY_RUN" = 1 ]; then
		warn "neither shasum nor sha256sum found - SHA256SUMS.txt can't be written"
		SHA_CMD=(shasum -a 256)
	else
		die "neither shasum nor sha256sum found (needed for SHA256SUMS.txt)"
	fi

	if [ "$WITH_WINDOWS" = 1 ]; then
		require_file "$WIN_MANIFEST" "it is part of the source tree; restore it from version control"
	fi
	local name
	for name in $NOTICE_FILES; do
		require_file "$name" "it is part of the source tree; restore it from version control"
	done
	info "version $V${COMMIT:+ (commit $COMMIT)}, output $OUT"
	info "building: $(targets_text)"
}

# targets_text describes what this run builds, e.g. "macOS app (universal), Linux
# x86-64 + ARM64; Windows skipped (--with-windows)".
targets_text() {
	local text="Linux x86-64 + ARM64"
	if [ "$NO_MAC" = 0 ]; then
		text="macOS app (universal), $text"
	fi
	if [ "$WITH_WINDOWS" = 1 ]; then
		text="$text, Windows x64 (untested)"
	else
		text="$text; Windows skipped (--with-windows)"
	fi
	printf '%s' "$text"
}

# ensure_icons runs the icon generator when an icon the build needs is missing. The
# Linux builds need none: they embed icons that are part of the source tree.
ICON_OK=1
ensure_icons() {
	local missing=""
	if [ "$WITH_WINDOWS" = 0 ] && [ "$NO_MAC" = 1 ]; then
		return 0
	fi
	step "Icons"
	if [ "$WITH_WINDOWS" = 1 ] && [ ! -f "$ICON_ICO" ]; then
		missing="$missing $ICON_ICO"
	fi
	if [ "$NO_MAC" = 0 ] && [ ! -f "$ICON_ICNS" ]; then
		missing="$missing $ICON_ICNS"
	fi
	if [ -z "$missing" ]; then
		info "already generated"
		return 0
	fi

	info "missing:$missing"
	if [ -f "$MAKE_ICONS" ] && [ "$HOST_OS" = Darwin ] && command -v swift >/dev/null 2>&1; then
		run swift "$MAKE_ICONS"
		if [ "$DRY_RUN" = 1 ]; then
			return 0
		fi
		if { [ "$WITH_WINDOWS" = 0 ] || [ -f "$ICON_ICO" ]; } && { [ "$NO_MAC" = 1 ] || [ -f "$ICON_ICNS" ]; }; then
			return 0
		fi
		if [ "$NO_MAC" = 0 ]; then
			die "$MAKE_ICONS ran but did not create every icon:$missing"
		fi
	elif [ "$NO_MAC" = 0 ]; then
		if [ "$DRY_RUN" = 1 ]; then
			warn "cannot generate$missing ($MAKE_ICONS and swift are needed)"
			return 0
		fi
		die "cannot generate$missing: $MAKE_ICONS and swift (Xcode Command Line Tools) are needed"
	fi

	if [ "$WITH_WINDOWS" = 1 ] && [ ! -f "$ICON_ICO" ]; then
		ICON_OK=0
		warn "no $ICON_ICO (it is generated on a Mac by $MAKE_ICONS); the Windows exe gets the default icon"
	fi
}

run_tests() {
	if [ "$SKIP_TESTS" = 1 ]; then
		step "Skipping go vet / go test (--skip-tests)"
		return 0
	fi
	step "Running go vet and go test ($HOST_GOOS/$HOST_GOARCH)"
	run "$GO" vet ./...
	run "$GO" test ./...
}

# windows_resources embeds the icon and the application manifest into the Windows
# exe through a .syso object that "go build" links automatically for windows/amd64.
# rsrc is fetched from the Go module proxy; when that fails (e.g. offline) the build
# continues with the previous .syso if there is one, else without resources. Only
# runs with --with-windows.
windows_resources() {
	step "Windows icon and manifest ($SYSO)"
	local args=(-arch amd64 -manifest "$WIN_MANIFEST")
	if [ "$ICON_OK" = 1 ]; then
		args+=(-ico "$ICON_ICO")
	fi
	if [ "$DRY_RUN" = 0 ]; then
		mkdir -p "$BUILD_DIR"
	fi
	RSRC_TMP="$BUILD_DIR/rsrc_windows_amd64.syso.tmp"
	rm -f "$RSRC_TMP"

	# rsrc is a host tool: build it for this machine, not for a cross target.
	if run env GOOS="$HOST_GOOS" GOARCH="$HOST_GOARCH" "$GO" run "$RSRC_MODULE" "${args[@]}" -o "$RSRC_TMP"; then
		if [ "$DRY_RUN" = 0 ]; then
			if [ ! -s "$RSRC_TMP" ]; then
				die "rsrc reported success but wrote nothing to $(rel "$RSRC_TMP")"
			fi
			mv -f "$RSRC_TMP" "$SYSO"
			info "wrote $SYSO"
		fi
	else
		rm -f "$RSRC_TMP"
		local why="rsrc failed (its first use downloads it, so it needs internet access)"
		if [ -f "$SYSO" ]; then
			warn "$why; reusing the existing $SYSO"
		else
			warn "$why; the Windows exe will have no icon or manifest"
		fi
	fi
	RSRC_TMP=""
}

# go_build GOOS GOARCH OUTPUT [EXTRA_LDFLAGS] cross-compiles ./cmd/chimeralink.
go_build() {
	local goos=$1 goarch=$2 out=$3 extra=${4:-}
	local ldflags="-s -w"
	if [ -n "$extra" ]; then
		ldflags="$ldflags $extra"
	fi
	ldflags="$ldflags -X $VERSION_PKG.Version=$V -X $VERSION_PKG.Commit=$COMMIT"
	# Baseline x86-64 so the binaries run on any 64-bit Intel/AMD CPU, whatever
	# GOAMD64 the developer has set.
	local level=()
	if [ "$goarch" = amd64 ]; then
		level=(GOAMD64=v1)
	fi
	info "$goos/$goarch -> $(rel "$out")"
	run env CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" ${level[@]+"${level[@]}"} \
		"$GO" build -trimpath -ldflags "$ldflags" -o "$out" ./cmd/chimeralink
}

build_binaries() {
	step "Building ChimeraLink $V for Linux"
	go_build linux amd64 "$OUT/chimeralink-linux-x64"
	go_build linux arm64 "$OUT/chimeralink-linux-arm64"

	if [ "$WITH_WINDOWS" = 1 ]; then
		step "Building ChimeraLink $V for Windows (untested)"
		go_build windows amd64 "$OUT/ChimeraLink-Windows-x64.exe" "-H windowsgui"
	fi

	if [ "$NO_MAC" = 1 ]; then
		return 0
	fi
	step "Building the macOS core (universal)"
	go_build darwin arm64 "$BUILD_DIR/chimeralink-darwin-arm64"
	go_build darwin amd64 "$BUILD_DIR/chimeralink-darwin-amd64"
	run lipo -create -output "$BUILD_DIR/chimeralink-core-universal" \
		"$BUILD_DIR/chimeralink-darwin-arm64" "$BUILD_DIR/chimeralink-darwin-amd64"
}

# stage_installers collects the builds that the Mac app bundles and offers through
# "Get ChimeraLink on another device": the two Linux binaries, plus the Windows exe
# with --with-windows.
stage_installers() {
	step "Staging installers for the macOS app ($(rel "$BUILD_DIR/installers"))"
	local files=("$OUT/chimeralink-linux-x64" "$OUT/chimeralink-linux-arm64")
	if [ "$WITH_WINDOWS" = 1 ]; then
		files+=("$OUT/ChimeraLink-Windows-x64.exe")
	fi
	run rm -rf "$BUILD_DIR/installers"
	run mkdir -p "$BUILD_DIR/installers"
	run cp "${files[@]}" "$BUILD_DIR/installers/"
}

build_mac_app() {
	step "Building ChimeraLink.app"
	run rm -rf "$OUT/ChimeraLink.app"
	run bash "$MAC_APP_SCRIPT" --core "$BUILD_DIR/chimeralink-core-universal" --version "$V" \
		--installers "$BUILD_DIR/installers" --out "$OUT"
	if [ "$DRY_RUN" = 0 ] && [ ! -d "$OUT/ChimeraLink.app" ]; then
		die "$MAC_APP_SCRIPT finished but $OUT/ChimeraLink.app does not exist"
	fi

	step "Zipping ChimeraLink.app"
	run rm -f "$OUT/ChimeraLink-macOS.zip"
	# The zip is published, so it holds the app and nothing about this Mac:
	# --norsrc --noextattr --noacl leave out the "._" entries that would carry this
	# Mac's extended attributes (com.apple.provenance and the like) and ACLs (the code
	# signature lives inside the bundle, not in attributes), and TZ=UTC writes the
	# entries' DOS times in UTC, so they don't reveal this Mac's time zone next to the
	# UTC times ditto also stores.
	run env TZ=UTC ditto -c -k --norsrc --noextattr --noacl --keepParent "$OUT/ChimeraLink.app" "$OUT/ChimeraLink-macOS.zip"
}

copy_install_scripts() {
	step "Copying install scripts"
	local name
	for name in install-linux.sh install-macos.sh; do
		if [ "$name" = install-macos.sh ] && [ "$NO_MAC" = 1 ]; then
			continue
		fi
		require_file "scripts/$name" "it is part of the source tree"
		run cp "scripts/$name" "$OUT/$name"
		run chmod 755 "$OUT/$name"
	done
}

# copy_notices copies ChimeraLink's license and the third-party notices next to the
# builds (build-macos-app.sh puts them into the Mac app too).
copy_notices() {
	step "Copying the license files"
	local name
	for name in $NOTICE_FILES; do
		run cp "$name" "$OUT/$name"
		run chmod 644 "$OUT/$name"
	done
}

# build_blender_addon zips the Blender add-on (blender/chimeralink_render) as a Blender
# extension: the same zip the app saves with "Get the Blender add-on" (a host tool, so
# it is run for this machine, not a cross target).
build_blender_addon() {
	step "Zipping the Blender add-on"
	run env GOOS="$HOST_GOOS" GOARCH="$HOST_GOARCH" "$GO" run ./blender/zipaddon "$OUT/chimeralink-blender.zip"
}

# artifact_names prints the release files of this build (the ones SHA256SUMS.txt
# covers), one per line.
artifact_names() {
	if [ "$NO_MAC" = 0 ]; then
		echo ChimeraLink-macOS.zip
	fi
	echo chimeralink-linux-x64
	echo chimeralink-linux-arm64
	if [ "$WITH_WINDOWS" = 1 ]; then
		echo ChimeraLink-Windows-x64.exe
	fi
	echo chimeralink-blender.zip
	if [ "$NO_MAC" = 0 ]; then
		echo install-macos.sh
	fi
	echo install-linux.sh
	echo LICENSE
	echo THIRD_PARTY_NOTICES.md
}

# output_names prints everything this build puts into the output directory.
output_names() {
	if [ "$NO_MAC" = 0 ]; then
		echo ChimeraLink.app
	fi
	artifact_names
	echo SHA256SUMS.txt
}

write_checksums() {
	step "Writing SHA256SUMS.txt"
	local names=()
	local name
	for name in $(artifact_names); do
		names+=("$name")
	done
	printf '    %s$ cd %s && %s > SHA256SUMS.txt%s\n' "$C_DIM" "$(shell_quote "$OUT")" \
		"$(shell_quote "${SHA_CMD[@]}" "${names[@]}")" "$C_RESET"
	if [ "$DRY_RUN" = 1 ]; then
		return 0
	fi
	cd "$OUT"
	"${SHA_CMD[@]}" "${names[@]}" >SHA256SUMS.txt.tmp
	mv -f SHA256SUMS.txt.tmp SHA256SUMS.txt
	cd "$ROOT"
}

# human_size BYTES prints a size the way Finder does (1 MB = 1000 * 1000 bytes).
human_size() {
	awk -v b="$1" 'BEGIN {
		split("B KB MB GB TB", unit, " ")
		i = 1
		while (b >= 1000 && i < 5) { b /= 1000; i++ }
		if (i == 1) printf "%d %s", b, unit[i]; else printf "%.1f %s", b, unit[i]
	}'
}

# size_of PATH prints the size of a file, or the disk usage of a directory.
size_of() {
	if [ -d "$1" ]; then
		human_size "$(($(du -sk "$1" | cut -f1) * 1024))"
	elif [ -f "$1" ]; then
		human_size "$(wc -c <"$1" | tr -d ' ')"
	else
		printf 'missing'
	fi
}

describe() {
	case $1 in
	ChimeraLink.app) echo "macOS app (Apple silicon + Intel)" ;;
	ChimeraLink-macOS.zip) echo "ChimeraLink.app, zipped for copying to other Macs" ;;
	chimeralink-linux-x64) echo "Linux x86-64, e.g. an Ubuntu laptop" ;;
	chimeralink-linux-arm64) echo "Linux ARM64 (e.g. Raspberry Pi with a 64-bit OS)" ;;
	ChimeraLink-Windows-x64.exe) echo "Windows 10/11, 64-bit (untested)" ;;
	chimeralink-blender.zip) echo "Blender add-on: renders started from Blender (4.2+)" ;;
	install-macos.sh) echo "installs ChimeraLink.app on a Mac" ;;
	install-linux.sh) echo "installs ChimeraLink on Linux (run it next to the binaries)" ;;
	LICENSE) echo "ChimeraLink's license (MIT)" ;;
	THIRD_PARTY_NOTICES.md) echo "licenses of the third-party software in the builds" ;;
	SHA256SUMS.txt) echo "checksums of the files above" ;;
	esac
}

# install_hints prints how to install what was built.
install_hints() {
	if [ "$NO_MAC" = 0 ]; then
		info "Install on this Mac:   $(shell_quote "$OUT/install-macos.sh")"
	fi
	info "Linux laptop:          get chimeralink-linux-x64 onto it (the Mac app's \"Get ChimeraLink on"
	info "                       another device\", scp or a USB stick), then in a terminal there:"
	info "                       chmod +x chimeralink-linux-x64 && ./chimeralink-linux-x64 install"
	if [ "$WITH_WINDOWS" = 1 ]; then
		info "Windows (untested):    copy ChimeraLink-Windows-x64.exe to the PC and run it"
	fi
}

summary() {
	local name
	if [ "$DRY_RUN" = 1 ]; then
		step "Dry run finished - nothing was built"
		info "A real run executes the commands above and writes to $OUT:"
		for name in $(output_names); do
			printf '      %-26s %s\n' "$name" "$(describe "$name")"
		done
		if [ "$WITH_WINDOWS" = 0 ]; then
			info "Windows is skipped; add --with-windows to build it too."
		fi
		return 0
	fi
	step "Done in ${SECONDS}s - ChimeraLink $V${COMMIT:+ ($COMMIT)} is in $OUT"
	printf '\n    %-26s %9s   %s\n' "File" "Size" "What it is"
	printf '    %-26s %9s   %s\n' "----" "----" "----------"
	for name in $(output_names); do
		printf '    %-26s %9s   %s\n' "$name" "$(size_of "$OUT/$name")" "$(describe "$name")"
	done
	if [ "$WITH_WINDOWS" = 0 ] && [ -e "$OUT/ChimeraLink-Windows-x64.exe" ]; then
		echo
		info "Note: ChimeraLink-Windows-x64.exe in $(rel "$OUT") is left over from an earlier build;"
		info "this build skipped Windows (add --with-windows), so it is not in SHA256SUMS.txt."
	fi
	echo
	install_hints
	if [ "$WARNINGS" -gt 0 ]; then
		printf '\n%s%s warning(s) - see above.%s\n' "$C_YELLOW" "$WARNINGS" "$C_RESET"
	else
		printf '\n%sAll good.%s\n' "$C_GREEN" "$C_RESET"
	fi
}

main() {
	parse_args "$@"
	resolve_version
	resolve_commit
	resolve_out
	if [ "$DRY_RUN" = 1 ]; then
		printf '%sDry run: printing commands only.%s\n' "$C_BOLD" "$C_RESET"
	fi
	preflight
	ensure_icons
	run_tests
	if [ "$WITH_WINDOWS" = 1 ]; then
		windows_resources
	fi
	build_binaries
	if [ "$NO_MAC" = 0 ]; then
		stage_installers
		build_mac_app
	fi
	copy_install_scripts
	copy_notices
	build_blender_addon
	write_checksums
	summary
}

main "$@"
