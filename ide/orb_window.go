package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gilvan-Borges/HiveMind/ide/internal/orb"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsrt "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	orbCollapsedW   = 152
	orbCollapsedH   = 152
	orbExpandedW    = 396
	orbExpandedH    = 540
	orbMinExpandedW = 320
	orbMinExpandedH = 420
)

// OrbApp is the Wails backend bound inside the independent floating Orb window (`--orb`).
type OrbApp struct {
	ctx       context.Context
	addr      string
	token     string
	client    *http.Client
	mu        sync.Mutex
	snap      orb.OrbSnapshot
	expanded  bool
	expandedW int
	expandedH int
	sawFront  bool
	// expandWake acorda watchOutsideClicks quando o painel abre (cap. 1).
	expandWake chan struct{}
	cancel     context.CancelFunc
}

func newOrbApp(addr, token string) *OrbApp {
	return &OrbApp{
		addr:   strings.TrimSpace(addr),
		token:  strings.TrimSpace(token),
		client: &http.Client{Timeout: 4 * time.Second},
		snap: orb.OrbSnapshot{
			Mood:       "idle",
			IDEVisible: true,
			Items:      []orb.OrbNotice{},
		},
		expandedW:  orbExpandedW,
		expandedH:  orbExpandedH,
		expandWake: make(chan struct{}, 1),
	}
}

func (o *OrbApp) startup(ctx context.Context) {
	o.ctx = ctx
	o.positionBottomRight(orbCollapsedW, orbCollapsedH)
	wailsrt.WindowSetAlwaysOnTop(o.ctx, true)
	wailsrt.WindowShow(o.ctx)
	go configureOrbNativeWindow("HiveMind Orb")
	streamCtx, cancel := context.WithCancel(ctx)
	o.mu.Lock()
	o.cancel = cancel
	o.mu.Unlock()
	go o.streamLoop(streamCtx)
	go o.watchOutsideClicks(streamCtx)
}

func (o *OrbApp) shutdown(_ context.Context) {
	o.mu.Lock()
	cancel := o.cancel
	o.cancel = nil
	o.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (o *OrbApp) positionBottomRight(w, h int) {
	if o.ctx == nil {
		return
	}
	screens, err := wailsrt.ScreenGetAll(o.ctx)
	if err != nil || len(screens) == 0 {
		return
	}
	target := screens[0]
	for _, sc := range screens {
		if sc.IsCurrent || sc.IsPrimary {
			target = sc
			break
		}
	}
	sw := target.Size.Width
	sh := target.Size.Height
	if sw <= 0 || sh <= 0 {
		return
	}
	x := sw - w - 24
	y := sh - h - 72
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	wailsrt.WindowSetPosition(o.ctx, x, y)
}

func (o *OrbApp) streamLoop(ctx context.Context) {
	if o.addr == "" {
		return
	}
	url := fmt.Sprintf("http://%s/events?token=%s", o.addr, o.token)
	failCount := 0
	for {
		if ctx.Err() != nil {
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return
		}
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			failCount++
			if failCount >= 4 {
				// Main IDE process exited; close Orb so no orphan window remains.
				if o.ctx != nil {
					wailsrt.Quit(o.ctx)
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(1 * time.Second):
				continue
			}
		}
		failCount = 0
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			raw := strings.TrimPrefix(line, "data: ")
			var snap orb.OrbSnapshot
			if json.Unmarshal([]byte(raw), &snap) == nil {
				o.mu.Lock()
				o.snap = snap
				o.mu.Unlock()
				if o.ctx != nil {
					wailsrt.EventsEmit(o.ctx, "hivemind:orb-state", snap)
				}
			}
		}
		_ = resp.Body.Close()
		if ctx.Err() != nil {
			return
		}
		failCount++
		if failCount >= 3 {
			if o.ctx != nil {
				wailsrt.Quit(o.ctx)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
	}
}

func (o *OrbApp) postAction(act orb.OrbAction) error {
	if o.addr == "" {
		return nil
	}
	data, err := json.Marshal(act)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/action", o.addr), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+o.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// IsOrbMode lets the frontend detect it is running inside the floating Orb window.
func (o *OrbApp) IsOrbMode() bool {
	return true
}

// GetOrbState returns the latest synchronized snapshot from the main IDE.
func (o *OrbApp) GetOrbState() orb.OrbSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.snap
}

// SetOrbExpanded resizes the floating Orb window while keeping its bottom-right
// anchor stable and clamped inside the current monitor (Spec 007 H005).
func (o *OrbApp) SetOrbExpanded(expanded bool) {
	if o.ctx == nil {
		return
	}
	o.mu.Lock()
	prev := o.expanded
	o.expanded = expanded
	o.mu.Unlock()
	if prev == expanded {
		return
	}
	if expanded {
		select {
		case o.expandWake <- struct{}{}:
		default:
		}
	}
	curX, curY := wailsrt.WindowGetPosition(o.ctx)
	curW, curH := wailsrt.WindowGetSize(o.ctx)
	targetW, targetH := orbCollapsedW, orbCollapsedH
	if expanded {
		o.mu.Lock()
		targetW, targetH = o.expandedW, o.expandedH
		o.sawFront = false
		o.mu.Unlock()
		if targetW < orbMinExpandedW {
			targetW = orbExpandedW
		}
		if targetH < orbMinExpandedH {
			targetH = orbExpandedH
		}
		focusOrbWindow("HiveMind Orb")
	}
	nextX := curX + (curW - targetW)
	nextY := curY + (curH - targetH)
	nextX, nextY = o.clampToScreen(nextX, nextY, targetW, targetH)
	wailsrt.WindowSetSize(o.ctx, targetW, targetH)
	wailsrt.WindowSetPosition(o.ctx, nextX, nextY)
}

// clampToScreen keeps the expanded Orb panel fully inside the current monitor
// so it never bleeds off-screen on small displays. Wails v2.17 screens do not
// expose their origin, so clamping uses (0,0) plus the current screen size.
func (o *OrbApp) clampToScreen(x, y, w, h int) (int, int) {
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	screens, err := wailsrt.ScreenGetAll(o.ctx)
	if err != nil || len(screens) == 0 {
		return x, y
	}
	target := screens[0]
	for i := range screens {
		if screens[i].IsCurrent {
			target = screens[i]
			break
		}
		if !target.IsPrimary && screens[i].IsPrimary {
			target = screens[i]
		}
	}
	maxX := target.Size.Width - w
	maxY := target.Size.Height - h
	if maxX < 0 {
		maxX = 0
	}
	if maxY < 0 {
		maxY = 0
	}
	if x > maxX {
		x = maxX
	}
	if y > maxY {
		y = maxY
	}
	return x, y
}

// StartOrbDrag initiates a native OS drag move on the floating Orb window.
func (o *OrbApp) StartOrbDrag() bool {
	return startOrbNativeDrag("HiveMind Orb")
}

// StartOrbResize grows the open Agent Hive box from the right edge, the bottom edge, or the corner.
func (o *OrbApp) StartOrbResize(edge string) bool {
	edge = strings.TrimSpace(strings.ToLower(edge))
	if edge != "e" && edge != "s" && edge != "se" {
		return false
	}
	return startOrbNativeResize("HiveMind Orb", edge, func(w, h int) {
		o.mu.Lock()
		o.expandedW, o.expandedH = w, h
		o.mu.Unlock()
	})
}

func (o *OrbApp) watchOutsideClicks(ctx context.Context) {
	outside := 0
	for {
		// Recolhido (o estado normal, o dia todo) não há clique externo a
		// observar: dorme até o painel abrir, em vez de ~6,7 despertares/s.
		waited, ok := o.waitWhileCollapsed(ctx)
		if !ok {
			return
		}
		if waited {
			outside = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(orbOutsidePoll):
		}
		o.mu.Lock()
		expanded := o.expanded
		saw := o.sawFront
		o.mu.Unlock()
		if !expanded || orbPointerDown() {
			outside = 0
			continue
		}
		if !orbForegroundIsOther("HiveMind Orb") {
			outside = 0
			if !saw {
				o.mu.Lock()
				o.sawFront = true
				o.mu.Unlock()
			}
			continue
		}
		if !saw {
			continue
		}
		outside++
		if outside < 2 {
			continue
		}
		outside = 0
		o.SetOrbExpanded(false)
		if o.ctx != nil {
			wailsrt.EventsEmit(o.ctx, "hivemind:orb-collapse", true)
		}
	}
}

// orbOutsidePoll é o intervalo da vigia de clique externo com o painel aberto.
const orbOutsidePoll = 150 * time.Millisecond

// waitWhileCollapsed bloqueia enquanto o painel estiver recolhido. waited diz se
// precisou esperar; ok é false se ctx terminou.
func (o *OrbApp) waitWhileCollapsed(ctx context.Context) (waited, ok bool) {
	for {
		o.mu.Lock()
		expanded := o.expanded
		o.mu.Unlock()
		if expanded {
			return waited, ctx.Err() == nil
		}
		waited = true
		select {
		case <-ctx.Done():
			return waited, false
		case <-o.expandWake:
		}
	}
}

func clampOrbExpanded(w, h, screenW, screenH int) (int, int) {
	if w < orbMinExpandedW {
		w = orbMinExpandedW
	}
	if h < orbMinExpandedH {
		h = orbMinExpandedH
	}
	if screenW > orbMinExpandedW+16 && w > screenW-16 {
		w = screenW - 16
	}
	if screenH > orbMinExpandedH+16 && h > screenH-16 {
		h = screenH - 16
	}
	return w, h
}

// ShowIDE restores and focuses the main HiveMind IDE window.
func (o *OrbApp) ShowIDE() error {
	return o.postAction(orb.OrbAction{Action: "show_ide"})
}

// SendHiveMessage starts an Agent Hive turn from the floating Orb (Spec 007 H005).
func (o *OrbApp) SendHiveMessage(text, workstream string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return o.postAction(orb.OrbAction{Action: "resident_send", Text: text, Workstream: workstream})
}

// CancelHiveTurn stops the running Agent Hive turn.
func (o *OrbApp) CancelHiveTurn() error {
	return o.postAction(orb.OrbAction{Action: "resident_cancel"})
}

// RespondHiveApproval answers a pending Agent Hive risk approval.
func (o *OrbApp) RespondHiveApproval(approvalId string, approved bool) error {
	if strings.TrimSpace(approvalId) == "" {
		return nil
	}
	return o.postAction(orb.OrbAction{Action: "resident_approve", ApprovalID: approvalId, Approved: approved})
}

// ClearHiveChat wipes the short-term Agent Hive session for the workstream.
func (o *OrbApp) ClearHiveChat(workstream string) error {
	return o.postAction(orb.OrbAction{Action: "resident_clear", Workstream: workstream})
}

// OpenHiveInIDE brings the IDE to front focused on the Agent Hive tab.
func (o *OrbApp) OpenHiveInIDE() error {
	return o.postAction(orb.OrbAction{Action: "open_resident"})
}

// OpenNotice restores the IDE and navigates straight to the clicked notification target.
func (o *OrbApp) OpenNotice(id string) error {
	return o.postAction(orb.OrbAction{Action: "open_notice", NoticeID: id})
}

// DismissNotice removes one item from the Orb feed.
func (o *OrbApp) DismissNotice(id string) error {
	return o.postAction(orb.OrbAction{Action: "dismiss_notice", NoticeID: id})
}

// ClearNotices clears all items from the Orb feed.
func (o *OrbApp) ClearNotices() error {
	return o.postAction(orb.OrbAction{Action: "clear_notices"})
}

// QuitAll shuts down both the main IDE and the floating Orb.
func (o *OrbApp) QuitAll() error {
	_ = o.postAction(orb.OrbAction{Action: "quit_all"})
	if o.ctx != nil {
		wailsrt.Quit(o.ctx)
	}
	return nil
}

// CloseOrbOnly closes just the floating Orb window while keeping the IDE open.
func (o *OrbApp) CloseOrbOnly() {
	if o.ctx != nil {
		wailsrt.Quit(o.ctx)
	}
}

func runOrbWindow(addr, token string) error {
	orbApp := newOrbApp(addr, token)
	return wails.Run(&options.App{
		Title:            "HiveMind Orb",
		Width:            orbCollapsedW,
		Height:           orbCollapsedH,
		MinWidth:         orbCollapsedW,
		MinHeight:        orbCollapsedH,
		DisableResize:    true,
		Frameless:        true,
		AlwaysOnTop:      true,
		BackgroundColour: &options.RGBA{R: 0, G: 0, B: 0, A: 0},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:  orbApp.startup,
		OnShutdown: orbApp.shutdown,
		Bind: []any{
			orbApp,
		},
		Windows: &windows.Options{
			WebviewIsTransparent:              true,
			WindowIsTranslucent:               true,
			BackdropType:                      windows.None,
			DisableWindowIcon:                 true,
			DisableFramelessWindowDecorations: true,
		},
		Mac: &mac.Options{
			WebviewIsTransparent: true,
			WindowIsTranslucent:  false,
		},
	})
}
