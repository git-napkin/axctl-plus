package hyprland

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func TestHyprWorkspaceRefIDString(t *testing.T) {
	tests := []struct {
		name string
		ws   hyprWorkspaceRef
		want string
	}{
		{name: "legacy numeric id", ws: hyprWorkspaceRef{ID: 4, Name: "4"}, want: "4"},
		{name: "hyprland 0.56 address name only", ws: hyprWorkspaceRef{Address: "3", Type: "numbered", Name: "3"}, want: "3"},
		{name: "name preferred over address", ws: hyprWorkspaceRef{Address: "0xabc", Name: "special:magic"}, want: "special:magic"},
		{name: "address fallback", ws: hyprWorkspaceRef{Address: "9"}, want: "9"},
		{name: "empty", ws: hyprWorkspaceRef{}, want: "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.ws.idString(); got != tt.want {
				t.Fatalf("idString() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseHyprlandVersion(t *testing.T) {
	tests := []struct {
		name string
		resp string
		want string
	}{
		{name: "json version", resp: `{"version":"0.55.0","tag":"v0.55.0"}`, want: "0.55.0"},
		{name: "json tag fallback", resp: `{"tag":"v0.54.2"}`, want: "v0.54.2"},
		{name: "text version", resp: "Hyprland 0.55.1 (git commit abc)", want: "0.55.1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseHyprlandVersion(tt.resp)
			if err != nil {
				t.Fatalf("parseHyprlandVersion() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("parseHyprlandVersion() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIsHyprlandVersionAtLeast055(t *testing.T) {
	tests := []struct {
		version string
		want    bool
	}{
		{version: "0.54.2", want: false},
		{version: "0.55.0", want: true},
		{version: "v0.55.1", want: true},
		{version: "1.0.0", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			got := isHyprlandVersionAtLeast(tt.version, 0, 55)
			if got != tt.want {
				t.Fatalf("isHyprlandVersionAtLeast(%q, 0, 55) = %v, want %v", tt.version, got, tt.want)
			}
		})
	}
}

func TestIsHyprlandVersionAtLeast057(t *testing.T) {
	tests := []struct {
		version string
		want    bool
	}{
		{version: "0.56.2", want: false},
		{version: "0.57.0", want: true},
		{version: "v0.57.1", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			if got := isHyprlandVersionAtLeast(tt.version, 0, 57); got != tt.want {
				t.Fatalf("isHyprlandVersionAtLeast(%q, 0, 57) = %v, want %v", tt.version, got, tt.want)
			}
		})
	}
}

func TestListWindowsWorkspaceIdentityByHyprlandVersion(t *testing.T) {
	tests := []struct {
		name           string
		version        string
		workspace      string
		wantID         string
		wantFull       bool
		wantSecondFull bool
	}{
		{
			name:      "0.56 keeps workspace name fallback",
			version:   `{"version":"0.56.2"}`,
			workspace: `{"address":"special:address","type":"special","name":"special:magic"}`,
			wantID:    "special:magic",
			wantFull:  true,
		},
		{
			name:      "0.57 uses address and preserves fullscreen distinction",
			version:   `{"version":"0.57.0"}`,
			workspace: `{"address":"special:address","type":"special","name":"special:magic"}`,
			wantID:    "special:address",
			wantFull:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			responses := map[string]string{
				"j/clients": fmt.Sprintf(`[
          {"address":"0x1","title":"special","class":"term","fullscreen":2,"workspace":%s},
          {"address":"0x2","title":"maximized","class":"editor","fullscreen":1,"workspace":{"address":"3","id":3,"type":"normal","name":"3"}}
        ]`, tt.workspace),
			}
			runFakeHyprlandSocketWithResponses(t, []string{tt.version}, responses)
			h := &Hyprland{signature: "test"}

			windows, err := h.ListWindows()
			if err != nil {
				t.Fatalf("ListWindows() error = %v", err)
			}
			if len(windows) != 2 {
				t.Fatalf("windows = %d, want 2", len(windows))
			}
			if windows[0].WorkspaceID != tt.wantID {
				t.Fatalf("special workspace id = %q, want %q", windows[0].WorkspaceID, tt.wantID)
			}
			if windows[0].IsFullscreen != tt.wantFull {
				t.Fatalf("fullscreen window IsFullscreen = %v, want %v", windows[0].IsFullscreen, tt.wantFull)
			}
			if windows[1].IsFullscreen != tt.wantSecondFull {
				t.Fatalf("maximized window IsFullscreen = %v, want %v", windows[1].IsFullscreen, tt.wantSecondFull)
			}
		})
	}
}

func TestListWorkspaces057UsesAddressForSpecialIdentity(t *testing.T) {
	responses := map[string]string{
		"j/workspaces": `[
      {"address":"special:address","type":"special","name":"special:magic","monitor":"HDMI-A-1"},
      {"address":"3","id":3,"type":"normal","name":"3","monitor":"HDMI-A-1"}
    ]`,
		"j/activeworkspace": `{"address":"special:address","type":"special","name":"special:magic","monitor":"HDMI-A-1"}`,
	}
	runFakeHyprlandSocketWithResponses(t, []string{`{"version":"0.57.0"}`}, responses)
	h := &Hyprland{signature: "test"}

	workspaces, err := h.ListWorkspaces()
	if err != nil {
		t.Fatalf("ListWorkspaces() error = %v", err)
	}
	if len(workspaces) != 2 {
		t.Fatalf("workspaces = %d, want 2", len(workspaces))
	}
	if workspaces[0].ID != "special:address" || !workspaces[0].IsActive {
		t.Fatalf("special workspace = (%q, active=%v), want (special:address, true)", workspaces[0].ID, workspaces[0].IsActive)
	}
	if workspaces[1].ID != "3" || workspaces[1].IsActive {
		t.Fatalf("normal workspace = (%q, active=%v), want (3, false)", workspaces[1].ID, workspaces[1].IsActive)
	}
}

func TestListMonitors057KeepsSpecialWorkspaceVisible(t *testing.T) {
	responses := map[string]string{
		"j/monitors": `[{"id":0,"name":"HDMI-A-1","width":1920,"height":1080,"refreshRate":60.0,"focused":true,"scale":1.0,"x":0,"y":0,"transform":0,"activeWorkspace":{"address":"3","id":3,"type":"normal","name":"3"},"specialWorkspace":{"address":"special:address","type":"special","name":"special:magic"}}]`,
	}
	runFakeHyprlandSocketWithResponses(t, []string{`{"version":"0.57.0"}`}, responses)
	h := &Hyprland{signature: "test"}

	monitors, err := h.ListMonitors()
	if err != nil {
		t.Fatalf("ListMonitors() error = %v", err)
	}
	if got := monitors[0].Metadata["active_workspace"]; got != "3" {
		t.Fatalf("active_workspace = %v, want 3", got)
	}
	if got := monitors[0].Metadata["visible_workspace"]; got != "special:address" {
		t.Fatalf("visible_workspace = %v, want special:address", got)
	}
}

func TestListMonitorsFallsBackToActiveWorkspaceWhenSpecialIsClosed(t *testing.T) {
	responses := map[string]string{
		"j/monitors": `[{"id":0,"name":"HDMI-A-1","width":1920,"height":1080,"refreshRate":60.0,"focused":true,"scale":1.0,"x":0,"y":0,"transform":0,"activeWorkspace":{"address":"3","id":3,"type":"normal","name":"3"},"specialWorkspace":{"address":"","type":"","name":""}}]`,
	}
	runFakeHyprlandSocketWithResponses(t, []string{`{"version":"0.57.0"}`}, responses)
	h := &Hyprland{signature: "test"}

	monitors, err := h.ListMonitors()
	if err != nil {
		t.Fatalf("ListMonitors() error = %v", err)
	}
	if got := monitors[0].Metadata["visible_workspace"]; got != "3" {
		t.Fatalf("visible_workspace = %v, want 3", got)
	}
}

func TestListMonitorsPreservesLegacySpecialWorkspaceID(t *testing.T) {
	responses := map[string]string{
		"j/monitors": `[{"id":0,"name":"HDMI-A-1","width":1920,"height":1080,"refreshRate":60.0,"focused":true,"scale":1.0,"x":0,"y":0,"transform":0,"activeWorkspace":{"id":3,"name":"3"},"specialWorkspace":{"id":-99,"name":"special"}}]`,
	}
	runFakeHyprlandSocketWithResponses(t, []string{`{"version":"0.56.2"}`}, responses)
	h := &Hyprland{signature: "test"}

	monitors, err := h.ListMonitors()
	if err != nil {
		t.Fatalf("ListMonitors() error = %v", err)
	}
	if got := monitors[0].Metadata["visible_workspace"]; got != "-99" {
		t.Fatalf("visible_workspace = %v, want -99", got)
	}
}

func TestListMonitorsAddsLogicalSizeWithoutChangingPhysicalSize(t *testing.T) {
	responses := map[string]string{
		"j/monitors": `[
      {"id":0,"name":"eDP-1","width":2880,"height":1800,"refreshRate":60.0,"focused":true,"scale":2.0,"x":0,"y":0,"transform":0,"activeWorkspace":{"id":1,"name":"1"},"specialWorkspace":{"id":0,"name":""}},
      {"id":1,"name":"DP-1","width":1920,"height":1080,"refreshRate":60.0,"focused":false,"scale":1.0,"x":1440,"y":0,"transform":0,"activeWorkspace":{"id":2,"name":"2"},"specialWorkspace":{"id":0,"name":""}},
      {"id":2,"name":"DP-2","width":1600,"height":900,"refreshRate":60.0,"focused":false,"scale":0.0,"x":3360,"y":0,"transform":0,"activeWorkspace":{"id":3,"name":"3"},"specialWorkspace":{"id":0,"name":""}}
    ]`,
	}
	runFakeHyprlandSocketWithResponses(t, []string{`{"version":"0.57.0"}`}, responses)
	h := &Hyprland{signature: "test"}

	monitors, err := h.ListMonitors()
	if err != nil {
		t.Fatalf("ListMonitors() error = %v", err)
	}
	if len(monitors) != 3 {
		t.Fatalf("monitors = %d, want 3", len(monitors))
	}
	wants := []struct {
		physicalWidth, physicalHeight int
		logicalWidth, logicalHeight   int
	}{
		{physicalWidth: 2880, physicalHeight: 1800, logicalWidth: 1440, logicalHeight: 900},
		{physicalWidth: 1920, physicalHeight: 1080, logicalWidth: 1920, logicalHeight: 1080},
		{physicalWidth: 1600, physicalHeight: 900, logicalWidth: 1600, logicalHeight: 900},
	}
	for i, want := range wants {
		got := monitors[i]
		if got.Width != want.physicalWidth || got.Height != want.physicalHeight {
			t.Errorf("monitor %d physical = %dx%d, want %dx%d", i, got.Width, got.Height, want.physicalWidth, want.physicalHeight)
		}
		if got.LogicalWidth != want.logicalWidth || got.LogicalHeight != want.logicalHeight {
			t.Errorf("monitor %d logical = %dx%d, want %dx%d", i, got.LogicalWidth, got.LogicalHeight, want.logicalWidth, want.logicalHeight)
		}
	}
}

func TestParseUrgentPayload(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    string
		wantUrg bool
	}{
		{name: "bare address", payload: "60bdfc709e70", want: "0x60bdfc709e70", wantUrg: true},
		{name: "bare address with 0x", payload: "0x60bdfc709e70", want: "0x60bdfc709e70", wantUrg: true},
		{name: "state urgent", payload: "1,0x60bdfc709e70", want: "0x60bdfc709e70", wantUrg: true},
		{name: "state clear", payload: "0,0x60bdfc709e70", want: "0x60bdfc709e70", wantUrg: false},
		{name: "state urgent without 0x", payload: "1,60bdfc709e70", want: "0x60bdfc709e70", wantUrg: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotUrg := parseUrgentPayload(tt.payload)
			if got != tt.want || gotUrg != tt.wantUrg {
				t.Fatalf("parseUrgentPayload(%q) = (%q, %v), want (%q, %v)", tt.payload, got, gotUrg, tt.want, tt.wantUrg)
			}
		})
	}
}

func TestDispatchVersionedRetriesAfterVersionParseFailure(t *testing.T) {
	commands := runFakeHyprlandSocket(t, []string{`{}`, `{"version":"0.55.0"}`})
	h := &Hyprland{signature: "test"}

	if err := h.Execute("kitty"); err != nil {
		t.Fatalf("Execute() first call error = %v", err)
	}
	if err := h.Execute("kitty"); err != nil {
		t.Fatalf("Execute() second call error = %v", err)
	}

	want := []string{
		"j/version",
		"dispatch exec kitty",
		"j/version",
		`dispatch hl.dsp.exec_cmd("kitty")`,
	}
	if got := commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %#v, want %#v", got, want)
	}
}

func TestHyprlandLegacyDispatcherCommands(t *testing.T) {
	tests := []struct {
		name string
		run  func(*Hyprland) error
		want string
	}{
		{name: "move window keeps shorthand direction", run: func(h *Hyprland) error { return h.MoveWindow("0x1", "l") }, want: "dispatch movewindow l,address:0x1"},
		{name: "switch workspace", run: func(h *Hyprland) error { return h.SwitchWorkspace("+1") }, want: "dispatch workspace +1"},
		{name: "toggle special workspace", run: func(h *Hyprland) error { return h.ToggleSpecialWorkspace("") }, want: "dispatch togglespecialworkspace"},
		{name: "execute", run: func(h *Hyprland) error { return h.Execute("kitty --class demo") }, want: "dispatch exec kitty --class demo"},
		{name: "move cursor", run: func(h *Hyprland) error { return h.MoveCursor(12, 34) }, want: "dispatch movecursor 12 34"},
		{name: "send shortcut", run: func(h *Hyprland) error { return h.SendShortcut("CONTROL", "c", "activewindow") }, want: "dispatch sendshortcut CONTROL,c,activewindow"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			commands := runFakeHyprlandSocket(t, []string{`{"version":"0.54.2"}`})
			h := &Hyprland{signature: "test"}

			if err := tt.run(h); err != nil {
				t.Fatalf("command error = %v", err)
			}

			want := []string{"j/version", tt.want}
			if got := commands(); !reflect.DeepEqual(got, want) {
				t.Fatalf("commands = %#v, want %#v", got, want)
			}
		})
	}
}

func TestHyprlandLuaDispatcherCommands(t *testing.T) {
	tests := []struct {
		name string
		run  func(*Hyprland) error
		want string
	}{
		{name: "focus direction normalizes shorthand", run: func(h *Hyprland) error { return h.FocusDir("l") }, want: `dispatch hl.dsp.focus({ direction = "left" })`},
		{name: "move window normalizes shorthand and targets window", run: func(h *Hyprland) error { return h.MoveWindow("0x1", "r") }, want: `dispatch hl.dsp.window.move({ direction = "right", window = "address:0x1" })`},
		{name: "resize window targets window", run: func(h *Hyprland) error { return h.ResizeWindow("0x1", 800, 600) }, want: `dispatch hl.dsp.window.resize({ x = 800, y = 600, window = "address:0x1" })`},
		{name: "switch workspace quotes relative target", run: func(h *Hyprland) error { return h.SwitchWorkspace("+1") }, want: `dispatch hl.dsp.focus({ workspace = "+1" })`},
		{name: "switch workspace quotes relative reverse target", run: func(h *Hyprland) error { return h.SwitchWorkspace("-1") }, want: `dispatch hl.dsp.focus({ workspace = "-1" })`},
		{name: "move workspace silent uses follow false", run: func(h *Hyprland) error { return h.MoveToWorkspaceSilent("0x1", "3") }, want: `dispatch hl.dsp.window.move({ workspace = "3", follow = false, window = "address:0x1" })`},
		{name: "toggle special workspace uses dispatcher object", run: func(h *Hyprland) error { return h.ToggleSpecialWorkspace("") }, want: "dispatch hl.dsp.workspace.toggle_special()"},
		{name: "toggle named special workspace quotes name", run: func(h *Hyprland) error { return h.ToggleSpecialWorkspace("magic") }, want: `dispatch hl.dsp.workspace.toggle_special("magic")`},
		{name: "dpms monitor", run: func(h *Hyprland) error { return h.SetDpms("DP-1", false) }, want: `dispatch hl.dsp.dpms({ action = "off", monitor = "DP-1" })`},
		{name: "close active window", run: func(h *Hyprland) error { return h.CloseWindow("") }, want: "dispatch hl.dsp.window.close()"},
		{name: "set maximized uses set action", run: func(h *Hyprland) error { return h.SetMaximized("", true) }, want: `dispatch hl.dsp.window.fullscreen({ mode = "maximized", action = "set" })`},
		{name: "unset maximized uses unset action", run: func(h *Hyprland) error { return h.SetMaximized("", false) }, want: `dispatch hl.dsp.window.fullscreen({ mode = "maximized", action = "unset" })`},
		{name: "group nav backwards", run: func(h *Hyprland) error { return h.GroupNav("l") }, want: "dispatch hl.dsp.group.prev()"},
		{name: "move cursor", run: func(h *Hyprland) error { return h.MoveCursor(12, 34) }, want: "dispatch hl.dsp.cursor.move({ x = 12, y = 34 })"},
		{name: "send shortcut", run: func(h *Hyprland) error {
			return h.SendShortcut("CONTROL", "c", "activewindow")
		}, want: `dispatch hl.dsp.send_shortcut({ mods = "CONTROL", key = "c", window = "activewindow" })`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			commands := runFakeHyprlandSocket(t, []string{`{"version":"0.55.0"}`})
			h := &Hyprland{signature: "test"}

			if err := tt.run(h); err != nil {
				t.Fatalf("command error = %v", err)
			}

			want := []string{"j/version", tt.want}
			if got := commands(); !reflect.DeepEqual(got, want) {
				t.Fatalf("commands = %#v, want %#v", got, want)
			}
		})
	}
}

func runFakeHyprlandSocket(t *testing.T, versions []string) func() []string {
	return runFakeHyprlandSocketWithResponses(t, versions, nil)
}

func runFakeHyprlandSocketWithResponses(t *testing.T, versions []string, responses map[string]string) func() []string {
	t.Helper()

	runtimeDir := t.TempDir()
	socketDir := filepath.Join(runtimeDir, "hypr", "test")
	if err := os.MkdirAll(socketDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	listener, err := net.Listen("unix", filepath.Join(socketDir, ".socket.sock"))
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	var mu sync.Mutex
	var commands []string
	done := make(chan struct{})

	go func() {
		defer close(done)
		versionIndex := 0
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				buf := make([]byte, 4096)
				n, err := conn.Read(buf)
				if err != nil {
					return
				}
				cmd := string(buf[:n])
				mu.Lock()
				commands = append(commands, cmd)
				mu.Unlock()
				if cmd == "j/version" {
					version := `{}`
					if len(versions) > 0 {
						version = versions[len(versions)-1]
					}
					if versionIndex < len(versions) {
						version = versions[versionIndex]
					}
					versionIndex++
					_, _ = conn.Write([]byte(version))
					return
				}
				if response, ok := responses[cmd]; ok {
					_, _ = conn.Write([]byte(response))
					return
				}
				_, _ = conn.Write([]byte("ok"))
			}()
		}
	}()

	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), commands...)
	}
}
