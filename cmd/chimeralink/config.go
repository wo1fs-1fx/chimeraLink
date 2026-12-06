package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"chimeralink/internal/app"
	"chimeralink/internal/protocol"
)

// configKey is a setting "chimeralink config" shows and changes.
type configKey struct {
	name  string
	value func(app.SettingsView) string
	parse func(string) (app.SettingsPatch, error)
}

// configKeys in display order (SPEC §8.4).
var configKeys = []configKey{
	{
		name:  "device_name",
		value: func(s app.SettingsView) string { return app.SafeText(s.DeviceName, protocol.MaxDeviceNameRunes) },
		parse: func(v string) (app.SettingsPatch, error) {
			v = strings.TrimSpace(v)
			if v == "" {
				return app.SettingsPatch{}, errors.New("device_name can't be empty")
			}
			return app.SettingsPatch{DeviceName: &v}, nil
		},
	},
	{
		name:  "download_dir",
		value: func(s app.SettingsView) string { return s.DownloadDir },
		parse: func(v string) (app.SettingsPatch, error) {
			if strings.TrimSpace(v) == "" {
				return app.SettingsPatch{}, errors.New("download_dir can't be empty")
			}
			abs, err := filepath.Abs(v) // relative to where the command runs, not the core
			if err != nil {
				return app.SettingsPatch{}, fmt.Errorf("download_dir: %w", err)
			}
			return app.SettingsPatch{DownloadDir: &abs}, nil
		},
	},
	{
		name:  "receive_mode",
		value: func(s app.SettingsView) string { return string(s.ReceiveMode) },
		parse: func(v string) (app.SettingsPatch, error) {
			m := protocol.ReceiveMode(strings.ToLower(strings.TrimSpace(v)))
			if !m.Valid() {
				return app.SettingsPatch{}, fmt.Errorf("receive_mode must be everyone, trusted or off (got %q)", v)
			}
			return app.SettingsPatch{ReceiveMode: &m}, nil
		},
	},
	boolKey("auto_accept_trusted", func(s app.SettingsView) bool { return s.AutoAcceptTrusted },
		func(p *app.SettingsPatch, b *bool) { p.AutoAcceptTrusted = b }),
	boolKey("copy_text_to_clipboard", func(s app.SettingsView) bool { return s.CopyTextToClipboard },
		func(p *app.SettingsPatch, b *bool) { p.CopyTextToClipboard = b }),
	boolKey("open_window_on_request", func(s app.SettingsView) bool { return s.OpenWindowOnRequest },
		func(p *app.SettingsPatch, b *bool) { p.OpenWindowOnRequest = b }),
	boolKey("notifications", func(s app.SettingsView) bool { return s.Notifications },
		func(p *app.SettingsPatch, b *bool) { p.Notifications = b }),
	boolKey("render_enabled", func(s app.SettingsView) bool { return s.RenderEnabled },
		func(p *app.SettingsPatch, b *bool) { p.RenderEnabled = b }),
	{
		name: "blender_path",
		value: func(s app.SettingsView) string {
			if s.BlenderPath == "" {
				return "auto"
			}
			return s.BlenderPath
		},
		parse: func(v string) (app.SettingsPatch, error) {
			v = strings.TrimSpace(v)
			if v == "" || strings.EqualFold(v, "auto") {
				auto := ""
				return app.SettingsPatch{BlenderPath: &auto}, nil
			}
			abs, err := filepath.Abs(v) // relative to where the command runs, not the core
			if err != nil {
				return app.SettingsPatch{}, fmt.Errorf("blender_path: %w", err)
			}
			return app.SettingsPatch{BlenderPath: &abs}, nil
		},
	},
}

// boolKey describes a yes/no setting.
func boolKey(name string, get func(app.SettingsView) bool, set func(*app.SettingsPatch, *bool)) configKey {
	return configKey{
		name:  name,
		value: func(s app.SettingsView) string { return strconv.FormatBool(get(s)) },
		parse: func(v string) (app.SettingsPatch, error) {
			b, err := parseBoolWord(v)
			if err != nil {
				return app.SettingsPatch{}, fmt.Errorf("%s %w", name, err)
			}
			var p app.SettingsPatch
			set(&p, &b)
			return p, nil
		},
	}
}

// parseBoolWord accepts true/false, on/off, yes/no and 1/0 (any case).
func parseBoolWord(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "on", "yes", "1":
		return true, nil
	case "false", "off", "no", "0":
		return false, nil
	}
	return false, fmt.Errorf("must be true or false (also on/off, yes/no), got %q", v)
}

func configKeyNames() []string {
	names := make([]string, 0, len(configKeys))
	for _, k := range configKeys {
		names = append(names, k.name)
	}
	return names
}

func lookupConfigKey(name string) (configKey, bool) {
	for _, k := range configKeys {
		if k.name == strings.ToLower(strings.TrimSpace(name)) {
			return k, true
		}
	}
	return configKey{}, false
}

// cmdConfig implements "chimeralink config", "config get KEY" and "config set KEY VALUE".
func (c *cli) cmdConfig(args []string) int {
	fs := c.flagSet("config", "config | config get KEY | config set KEY VALUE\n\nKeys: "+strings.Join(configKeyNames(), ", "))
	pos, code, ok := c.parse(fs, args)
	if !ok {
		return code
	}
	dir, err := c.dir()
	if err != nil {
		c.errorf("%v", err)
		return exitFail
	}
	ctx, stop := signalContext()
	defer stop()
	switch {
	case len(pos) == 0 || (len(pos) == 1 && pos[0] == "list"):
		return c.configList(ctx, dir)
	case len(pos) == 2 && pos[0] == "get":
		key, ok := c.configKeyArg(pos[1])
		if !ok {
			return exitUsage
		}
		s, ok := c.loadSettings(ctx, dir)
		if !ok {
			return exitFail
		}
		c.printf("%s\n", key.value(s))
		return exitOK
	case len(pos) >= 3 && pos[0] == "set":
		key, ok := c.configKeyArg(pos[1])
		if !ok {
			return exitUsage
		}
		// Unquoted words are joined: "config set device_name Morgan's Laptop".
		patch, err := key.parse(strings.Join(pos[2:], " "))
		if err != nil {
			c.errorf("%v", err)
			return exitUsage
		}
		return c.configSet(ctx, dir, key, patch)
	}
	fs.Usage()
	return exitUsage
}

// configKeyArg resolves a key name or explains the valid ones.
func (c *cli) configKeyArg(name string) (configKey, bool) {
	key, ok := lookupConfigKey(name)
	if !ok {
		c.errorf("unknown setting %q; settings: %s", name, strings.Join(configKeyNames(), ", "))
	}
	return key, ok
}

// configList prints every setting.
func (c *cli) configList(ctx context.Context, dir string) int {
	s, ok := c.loadSettings(ctx, dir)
	if !ok {
		return exitFail
	}
	for _, k := range configKeys {
		c.printf("%-24s %s\n", k.name, k.value(s))
	}
	return exitOK
}

// loadSettings reads the settings from the running core, else from config.json.
func (c *cli) loadSettings(ctx context.Context, dir string) (app.SettingsView, bool) {
	client, _, err := findRunningOrWait(ctx, dir)
	if err == nil {
		defer client.Close()
		st, err := client.State(ctx)
		if err != nil {
			c.errorf("%s", apiMessage(err))
			return app.SettingsView{}, false
		}
		return st.Settings, true
	}
	if ctx.Err() != nil {
		return app.SettingsView{}, false
	}
	s, err := app.ReadSettings(dir) // never writes
	if err != nil {
		c.errorf("%v", err)
		return app.SettingsView{}, false
	}
	return s, true
}

// configSet changes a setting in the running core (PATCH /api/local/settings), or
// in config.json while no core runs.
func (c *cli) configSet(ctx context.Context, dir string, key configKey, patch app.SettingsPatch) int {
	for attempt := 0; attempt < 2; attempt++ {
		client, _, err := findRunningOrWait(ctx, dir)
		if err == nil {
			defer client.Close()
			s, err := client.PatchSettings(ctx, patch)
			if err != nil {
				c.errorf("%s", apiMessage(err))
				return exitFail
			}
			c.printf("%s = %s\n", key.name, key.value(s))
			return exitOK
		}
		if !errors.Is(err, app.ErrNotRunning) {
			c.errorf("%v", err)
			return exitFail
		}
		s, err := app.SaveSettings(dir, patch)
		if _, raced := errors.AsType[*app.CoreRunningError](err); raced {
			continue // a core started meanwhile: change it there
		}
		if err != nil {
			c.errorf("%v", err)
			return exitFail
		}
		c.printf("%s = %s (saved; ChimeraLink isn't running and uses it when it starts)\n", key.name, key.value(s))
		return exitOK
	}
	c.errorf("ChimeraLink is starting; try again in a moment")
	return exitFail
}
