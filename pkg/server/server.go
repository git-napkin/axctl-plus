package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"

	"axctl/pkg/ipc"
)

type Server struct {
	compositor ipc.Compositor
	socketPath string
	cache      *ipc.StateCache
	clients    map[net.Conn]*eventClient
	clientsMu  sync.RWMutex
	idleMgr    *IdleManager

	// ConfigReloader re-applies the TOML file after Config.Set.
	// Set by main.go to avoid a server → config → server import cycle.
	ConfigReloader func()
}

// eventClient serializes every server-to-client message after subscription.
// If its bounded queue fills, the connection is closed so the client cannot
// keep consuming an incomplete event stream. Reconnecting and calling
// System.Subscribe always starts with a fresh State.Dump.
type eventClient struct {
	conn      net.Conn
	out       chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

const eventClientQueueSize = 256

func newEventClient(conn net.Conn) *eventClient {
	return &eventClient{
		conn: conn,
		out:  make(chan []byte, eventClientQueueSize),
		done: make(chan struct{}),
	}
}

// enqueue is non-blocking. On overflow, closing the socket is an explicit
// resync signal: the client must reconnect and subscribe to receive a full
// snapshot rather than silently missing state changes.
func (ec *eventClient) enqueue(data []byte) bool {
	select {
	case <-ec.done:
		return false
	default:
	}

	select {
	case ec.out <- data:
		return true
	case <-ec.done:
		return false
	default:
		ec.close()
		return false
	}
}

func (ec *eventClient) close() {
	ec.closeOnce.Do(func() {
		close(ec.done)
		_ = ec.conn.Close()
	})
}

func (ec *eventClient) writeLoop() {
	for {
		select {
		case <-ec.done:
			return
		case data := <-ec.out:
			if err := writeAll(ec.conn, data); err != nil {
				ec.close()
				return
			}
		}
	}
}

func writeAll(conn net.Conn, data []byte) error {
	for len(data) > 0 {
		n, err := conn.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func New(c ipc.Compositor, path string) *Server {
	idleMgr, err := NewIdleManager()
	if err != nil {
		fmt.Printf("Warning: Failed to initialize Wayland Idle Manager: %v\n", err)
	}

	s := &Server{
		compositor: c,
		socketPath: path,
		cache:      ipc.NewStateCache(),
		clients:    make(map[net.Conn]*eventClient),
		idleMgr:    idleMgr,
	}
	if idleMgr != nil {
		idleMgr.SetIdleMonitorCallback(s.handleIdleMonitorChanged)
	}
	s.initCache()
	go s.watchEvents()
	return s
}

func (s *Server) initCache() {
	w, err := s.compositor.ListWindows()
	if err == nil {
		s.cache.SetWindows(w)
	}

	if activeID, err := s.compositor.ActiveWindow(); err == nil && activeID != "" {
		s.cache.MarkWindowFocused(activeID)
	}

	ws, err := s.compositor.ListWorkspaces()
	if err == nil {
		s.cache.SetWorkspaces(ws)
	}

	m, err := s.compositor.ListMonitors()
	if err == nil {
		s.cache.SetMonitors(m)
	}
}

func (s *Server) watchEvents() {
	events, err := s.compositor.Subscribe()
	if err != nil {
		fmt.Printf("[Server] Error subscribing to events: %v\n", err)
		return
	}

	for e := range events {
		switch e.Type {
		case ipc.EventWindowCreated:
			if e.Window != nil {
				s.cache.AddWindow(*e.Window)
				s.broadcastEvent("Event.WindowCreated", e.Window)
			}
		case ipc.EventWindowClosed:
			if id := eventID(e.Payload); id != "" {
				s.cache.RemoveWindow(id)
				s.broadcastEvent("Event.WindowClosed", map[string]string{"ID": id})
			}
		case ipc.EventWindowFocused:
			if addr, ok := e.Payload["address"].(string); ok {
				s.cache.MarkWindowFocused(addr)
			}
			if e.Window != nil && e.Window.ID != "" && !s.cache.HasWindow(e.Window.ID) {
				s.cache.AddWindow(*e.Window)
			}
			s.broadcastEvent("Event.WindowFocused", e.Payload)
		case ipc.EventWindowTitleChanged:
			if id := eventID(e.Payload); id != "" {
				if title, ok := e.Payload["title"].(string); ok {
					s.cache.UpdateWindowTitle(id, title)
				}
			}
			s.broadcastEvent("Event.WindowTitleChanged", e.Payload)
		case ipc.EventWindowUrgent:
			if addr, ok := e.Payload["address"].(string); ok {
				urgent, _ := e.Payload["urgent"].(bool)
				s.cache.UpdateWindowUrgent(addr, urgent)
				s.broadcastEvent("Event.WindowUrgent", map[string]interface{}{
					"address": addr,
					"urgent":  urgent,
				})
			}
		case ipc.EventWorkspaceChanged:
			s.initCache()
			if name, ok := e.Payload["name"].(string); ok {
				s.broadcastEvent("Event.WorkspaceChanged", map[string]string{"Name": name})
			} else {
				s.broadcastEvent("Event.WorkspaceChanged", e.Payload)
			}
		case ipc.EventWindowMoved:
			if id := eventID(e.Payload); id != "" {
				if ws, ok := e.Payload["workspace"].(string); ok {
					monitor, _ := e.Payload["monitor"].(string)
					s.cache.UpdateWindowWorkspace(id, ws, monitor)
					s.broadcastEvent("Event.WindowMoved", map[string]string{"ID": id, "WorkspaceID": ws})
				}
			}
		case ipc.EventMonitorChanged:
			s.initCache()
			s.broadcastEvent("Event.MonitorChanged", e.Payload)
		case ipc.EventConfigReloaded:
			s.initCache()
			s.broadcastEvent("Event.ConfigReloaded", nil)
		case ipc.EventFullscreenChanged:
			if id := eventID(e.Payload); id != "" {
				s.cache.UpdateWindowState(id, payloadBool(e.Payload, "fullscreen"))
			}
			s.broadcastEvent("Event.FullscreenChanged", e.Payload)
		case ipc.EventFocusedMonitorChanged:
			s.initCache()
			s.broadcastEvent("Event.FocusedMonitorChanged", e.Payload)
		default:
			if addr, ok := e.Payload["address"].(string); ok {
				if floating, ok := e.Payload["floating"].(bool); ok {
					s.cache.UpdateWindowFloating(addr, floating)
					s.broadcastEvent("Event.FloatingChanged", e.Payload)
					continue
				}
			}
			s.initCache()
			s.broadcastEvent("Event.CacheRefreshed", nil)
		}
	}
}

type Request struct {
	ID     interface{}     `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type Response struct {
	ID     interface{} `json:"id"`
	Result interface{} `json:"result,omitempty"`
	Error  string      `json:"error,omitempty"`
}

// Start listens on the daemon socket. It is an alias for ListenAndServe so
// callers cannot skip SO_PEERCRED / 0600 by using the older entrypoint.
func (s *Server) Start() error {
	return s.ListenAndServe()
}

func (s *Server) resolveID(id string) (string, error) {
	if id != "" {
		return id, nil
	}
	return s.compositor.ActiveWindow()
}

func (s *Server) handleConnection(conn net.Conn) {
	defer func() {
		s.clientsMu.Lock()
		if ec, ok := s.clients[conn]; ok {
			delete(s.clients, conn)
			ec.close()
		}
		s.clientsMu.Unlock()
		_ = conn.Close()
	}()

	dec := json.NewDecoder(conn)

	for {
		var req Request
		if err := dec.Decode(&req); err != nil {
			return
		}

		resp := Response{ID: req.ID}

		var err error
		var result interface{}

		switch req.Method {
		case "Window.List":
			result = s.cache.GetWindows()
		case "Window.Active":
			var activeID string
			activeID, err = s.compositor.ActiveWindow()
			if err == nil {
				result = map[string]string{"id": activeID}
			}
		case "Window.Focus":
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.FocusWindow(p.ID)
		case "Window.FocusDir":
			var p struct {
				Direction string `json:"direction"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.FocusDir(p.Direction)
		case "Window.Close":
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.CloseWindow(id)
		case "Window.Move":
			var p struct {
				ID        string `json:"id"`
				Direction string `json:"direction"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.MoveWindow(id, p.Direction)
		case "Window.Resize":
			var p struct {
				ID     string `json:"id"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.ResizeWindow(id, p.Width, p.Height)
		case "Window.ToggleFloating":
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.ToggleFloating(id)
		case "Window.Fullscreen":
			var p struct {
				ID    string `json:"id"`
				State bool   `json:"state"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.SetFullscreen(id, p.State)
		case "Window.Maximize":
			var p struct {
				ID    string `json:"id"`
				State bool   `json:"state"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.SetMaximized(id, p.State)
		case "Window.Pin":
			var p struct {
				ID    string `json:"id"`
				State bool   `json:"state"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.PinWindow(id, p.State)
		case "Window.ToggleGroup":
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.ToggleGroup(id)
		case "Window.GroupNav":
			var p struct {
				Direction string `json:"direction"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.GroupNav(p.Direction)
		case "Window.LayoutProp":
			var p struct {
				ID    string `json:"id"`
				Key   string `json:"key"`
				Value string `json:"value"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.SetLayoutProperty(id, p.Key, p.Value)
		case "Window.MovePixel":
			var p struct {
				ID string `json:"id"`
				X  int    `json:"x"`
				Y  int    `json:"y"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.ID)
			err = s.compositor.MoveWindowPixel(id, p.X, p.Y)
		case "Window.MoveToWorkspaceSilent":
			var p struct {
				WindowID    string `json:"window_id"`
				WorkspaceID string `json:"workspace_id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.WindowID)
			err = s.compositor.MoveToWorkspaceSilent(id, p.WorkspaceID)

		case "Workspace.List":
			result = s.cache.GetWorkspaces()
		case "Workspace.Active":
			var ws *ipc.Workspace
			ws, err = s.compositor.ActiveWorkspace()
			if err == nil {
				result = ws
			}
		case "Workspace.Switch":
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.SwitchWorkspace(p.ID)
		case "Workspace.MoveTo":
			var p struct {
				WindowID    string `json:"window_id"`
				WorkspaceID string `json:"workspace_id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.WindowID)
			err = s.compositor.MoveToWorkspace(id, p.WorkspaceID)
		case "Workspace.ToggleSpecial":
			var p struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.ToggleSpecialWorkspace(p.Name)

		case "Monitor.List":
			result = s.cache.GetMonitors()
		case "Monitor.Focus":
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.FocusMonitor(p.ID)
		case "Monitor.MoveTo":
			var p struct {
				WindowID  string `json:"window_id"`
				MonitorID string `json:"monitor_id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			id, _ := s.resolveID(p.WindowID)
			err = s.compositor.MoveToMonitor(id, p.MonitorID)
		case "Monitor.SetDpms":
			var p struct {
				MonitorID string `json:"monitor_id"`
				On        bool   `json:"on"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.SetDpms(p.MonitorID, p.On)

		case "Layout.Set":
			var p struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.SetLayout(p.Name)

		case "Config.Get":
			var p struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			result, err = s.compositor.GetConfig(p.Key)
		case "Config.Set":
			var p struct {
				Key   string      `json:"key"`
				Value interface{} `json:"value"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.SetConfig(p.Key, p.Value)
			if err == nil && s.ConfigReloader != nil {
				s.ConfigReloader()
			}
		case "Config.Apply":
			var p struct {
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			var payload ipc.ConfigUniversal
			if err := json.Unmarshal([]byte(p.Payload), &payload); err != nil {
				resp.Error = fmt.Sprintf("invalid json payload: %v", err)
				break
			}
			handler := NewConfigHandler(s.compositor)
			err = handler.ApplyConfig(payload)

		case "Config.Batch":
			var p struct {
				Configs map[string]interface{} `json:"configs"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.BatchConfig(p.Configs)
		case "Config.KeybindsBatch":
			var p struct {
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.BatchKeybinds(p.Payload)
		case "Config.RawBatch":
			var p struct {
				Command string `json:"command"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.RawBatch(p.Command)
		case "Config.Reload":
			err = s.compositor.ReloadConfig()
		case "Config.GetAnimations":
			result, err = s.compositor.GetAnimations()
		case "Config.BindKey":
			var p struct {
				Mods    string `json:"mods"`
				Key     string `json:"key"`
				Command string `json:"command"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.BindKey(p.Mods, p.Key, p.Command)
		case "Config.UnbindKey":
			var p struct {
				Mods string `json:"mods"`
				Key  string `json:"key"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.UnbindKey(p.Mods, p.Key)

		case "System.Execute":
			var p struct {
				Command string `json:"command"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.Execute(p.Command)
		case "System.GetCursorPosition":
			var x, y int
			x, y, err = s.compositor.GetCursorPosition()
			if err == nil {
				result = map[string]int{"x": x, "y": y}
			}
		case "System.MoveCursor":
			var p struct {
				X int `json:"x"`
				Y int `json:"y"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.MoveCursor(p.X, p.Y)
		case "System.SendShortcut":
			var p struct {
				Mods   string `json:"mods"`
				Key    string `json:"key"`
				Window string `json:"window"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.SendShortcut(p.Mods, p.Key, p.Window)
		case "System.IdleInhibit":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				On bool `json:"on"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.Inhibit(p.On)
		case "System.IdleWait":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				TimeoutMs uint32 `json:"timeout_ms"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.WaitIdle(p.TimeoutMs)
		case "System.ResumeWait":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				TimeoutMs uint32 `json:"timeout_ms"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.WaitResume(p.TimeoutMs)
		case "System.InputIdleWait":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				TimeoutMs uint32 `json:"timeout_ms"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.WaitInputIdle(p.TimeoutMs)
		case "System.InputResumeWait":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				TimeoutMs uint32 `json:"timeout_ms"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.WaitInputResume(p.TimeoutMs)
		case "System.IsIdle":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				TimeoutMs uint32 `json:"timeout_ms"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			isIdle, e := s.idleMgr.IsIdle(p.TimeoutMs)
			err = e
			if err == nil {
				result = boolString(isIdle)
			}
		case "System.IsInhibited":
			if !s.requireIdle(&resp) {
				break
			}
			result = boolString(s.idleMgr.IsInhibited())
		case "System.IsInputIdle":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				TimeoutMs uint32 `json:"timeout_ms"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			isIdle, e := s.idleMgr.IsInputIdle(p.TimeoutMs)
			err = e
			if err == nil {
				result = boolString(isIdle)
			}
		case "System.IdleMonitorCreate":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				TimeoutMs         *uint32 `json:"timeout_ms"`
				RespectInhibitors *bool   `json:"respect_inhibitors"`
				Enabled           *bool   `json:"enabled"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			timeoutMs := uint32(0)
			respectInhibitors := true
			enabled := true
			if p.TimeoutMs != nil {
				timeoutMs = *p.TimeoutMs
			}
			if p.RespectInhibitors != nil {
				respectInhibitors = *p.RespectInhibitors
			}
			if p.Enabled != nil {
				enabled = *p.Enabled
			}
			state, e := s.idleMgr.CreateIdleMonitor(timeoutMs, respectInhibitors, enabled)
			err = e
			if err == nil {
				result = state
			}
		case "System.IdleMonitorUpdate":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				ID                uint32  `json:"id"`
				TimeoutMs         *uint32 `json:"timeout_ms"`
				RespectInhibitors *bool   `json:"respect_inhibitors"`
				Enabled           *bool   `json:"enabled"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			current, e := s.idleMgr.GetIdleMonitor(p.ID)
			if e != nil {
				err = e
				break
			}
			timeoutMs := current.TimeoutMs
			respectInhibitors := current.RespectInhibitors
			enabled := current.Enabled
			if p.TimeoutMs != nil {
				timeoutMs = *p.TimeoutMs
			}
			if p.RespectInhibitors != nil {
				respectInhibitors = *p.RespectInhibitors
			}
			if p.Enabled != nil {
				enabled = *p.Enabled
			}
			state, e := s.idleMgr.UpdateIdleMonitor(p.ID, timeoutMs, respectInhibitors, enabled)
			err = e
			if err == nil {
				result = state
			}
		case "System.IdleMonitorGet":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				ID uint32 `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			state, e := s.idleMgr.GetIdleMonitor(p.ID)
			err = e
			if err == nil {
				result = state
			}
		case "System.IdleMonitorDestroy":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				ID uint32 `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.DestroyIdleMonitor(p.ID)
		case "System.IdleInhibitorCreate":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				Enabled *bool `json:"enabled"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			enabled := false
			if p.Enabled != nil {
				enabled = *p.Enabled
			}
			state, e := s.idleMgr.CreateIdleInhibitor(enabled)
			err = e
			if err == nil {
				result = state
			}
		case "System.IdleInhibitorSet":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				ID      uint32 `json:"id"`
				Enabled bool   `json:"enabled"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			state, e := s.idleMgr.SetIdleInhibitorEnabled(p.ID, p.Enabled)
			err = e
			if err == nil {
				result = state
			}
		case "System.IdleInhibitorGet":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				ID uint32 `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			state, e := s.idleMgr.GetIdleInhibitor(p.ID)
			err = e
			if err == nil {
				result = state
			}
		case "System.IdleInhibitorDestroy":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				ID uint32 `json:"id"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.DestroyIdleInhibitor(p.ID)
		case "System.InhibitSystem":
			if !s.requireIdle(&resp) {
				break
			}
			var p struct {
				On bool `json:"on"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.idleMgr.InhibitSystem(p.On)
		case "System.IsSystemInhibited":
			if !s.requireIdle(&resp) {
				break
			}
			result = boolString(s.idleMgr.IsSystemInhibited())
		case "System.AppInhibitCheck":
			var p struct {
				Patterns []string `json:"patterns"`
			}
			if len(req.Params) > 0 {
				if err := json.Unmarshal(req.Params, &p); err != nil {
					resp.Error = fmt.Sprintf("invalid params: %v", err)
					break
				}
			}
			result = AppInhibitorCheck(s.cache.GetWindows(), p.Patterns)
		case "System.MediaInhibitCheck":
			result, err = MediaInhibitorCheck()
		case "System.GetCapabilities":
			result, err = s.compositor.GetCapabilities()
		case "System.Exit":
			err = s.compositor.Exit()
		case "System.SwitchKeyboardLayout":
			var p struct {
				Action string `json:"action"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			if p.Action == "" {
				p.Action = "next"
			}
			err = s.compositor.SwitchKeyboardLayout(p.Action)
		case "System.SetKeyboardLayouts":
			var p struct {
				Layouts  string `json:"layouts"`
				Variants string `json:"variants"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				resp.Error = fmt.Sprintf("invalid params: %v", err)
				break
			}
			err = s.compositor.SetKeyboardLayouts(p.Layouts, p.Variants)
		case "Darkmode.On":
			err = SetDarkMode(true)
		case "Darkmode.Off":
			err = SetDarkMode(false)
		case "Darkmode.Toggle":
			dark, derr := IsDarkMode()
			if derr != nil {
				err = derr
				break
			}
			err = SetDarkMode(!dark)
		case "Darkmode.Status":
			dark, derr := IsDarkMode()
			if derr != nil {
				err = derr
				break
			}
			result = map[string]bool{"dark": dark}
		case "System.Subscribe":
			s.subscribe(conn)
			result = "subscribed"

		default:
			resp.Error = "method not found"
		}

		if err != nil {
			resp.Error = err.Error()
		} else if result != nil {
			resp.Result = result
		} else {
			resp.Result = "ok"
		}

		data, err := json.Marshal(resp)
		if err != nil {
			return
		}
		if !s.writeClientMessage(conn, append(data, '\n')) {
			return
		}
	}
}

type StateDump struct {
	Windows    []ipc.Window    `json:"windows"`
	Workspaces []ipc.Workspace `json:"workspaces"`
	Monitors   []ipc.Monitor   `json:"monitors"`
}

type Notification struct {
	JSONRPC string      `json:"jsonrpc"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params,omitempty"`
	State   *StateDump  `json:"state,omitempty"`
}

func (s *Server) broadcastEvent(method string, params interface{}) {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()

	if len(s.clients) == 0 {
		return
	}

	notif := Notification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
		State:   s.stateDump(),
	}

	data, err := json.Marshal(notif)
	if err != nil {
		return
	}
	data = append(data, '\n')

	for _, ec := range s.clients {
		ec.enqueue(data)
	}
}

func (s *Server) subscribe(conn net.Conn) {
	s.clientsMu.Lock()
	defer s.clientsMu.Unlock()

	ec, ok := s.clients[conn]
	if !ok {
		ec = newEventClient(conn)
		s.clients[conn] = ec
		go ec.writeLoop()
	}

	data, err := json.Marshal(Notification{
		JSONRPC: "2.0",
		Method:  "State.Dump",
		State:   s.stateDump(),
	})
	if err == nil {
		ec.enqueue(append(data, '\n'))
	}
}

func (s *Server) stateDump() *StateDump {
	return &StateDump{
		Windows:    s.cache.GetWindows(),
		Workspaces: s.cache.GetWorkspaces(),
		Monitors:   s.cache.GetMonitors(),
	}
}

// writeClientMessage sends RPC replies through the subscription writer once a
// connection has subscribed, keeping them from interleaving with notifications.
func (s *Server) writeClientMessage(conn net.Conn, data []byte) bool {
	s.clientsMu.RLock()
	ec, subscribed := s.clients[conn]
	if subscribed {
		ok := ec.enqueue(data)
		s.clientsMu.RUnlock()
		return ok
	}
	s.clientsMu.RUnlock()
	return writeAll(conn, data) == nil
}

func (s *Server) handleIdleMonitorChanged(id uint32, isIdle bool) {
	params := map[string]interface{}{
		"id":      id,
		"is_idle": isIdle,
	}
	s.broadcastEvent("Event.IdleMonitorChanged", params)
}

func (s *Server) requireIdle(resp *Response) bool {
	if s.idleMgr == nil {
		resp.Error = "Idle management not supported on this session"
		return false
	}
	return true
}

func eventID(payload map[string]interface{}) string {
	if addr, ok := payload["address"].(string); ok {
		return addr
	}
	if id, ok := payload["id"].(string); ok {
		return id
	}
	switch id := payload["id"].(type) {
	case int:
		return strconv.Itoa(id)
	case float64:
		return strconv.Itoa(int(id))
	}
	return ""
}

func payloadBool(payload map[string]interface{}, key string) bool {
	switch v := payload[key].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	case int:
		return v == 1
	case float64:
		return v == 1
	}
	return false
}

func boolString(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
