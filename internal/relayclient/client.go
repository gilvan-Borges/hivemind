package relayclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/gilvan-Borges/HiveMind/internal/remote"
	"github.com/gilvan-Borges/HiveMind/relaywire"
)

// Options wires the relay client to the local bridge.
type Options struct {
	ConfigPath string
	Handler    http.Handler
	// PrepareLocal marks the in-process hop. The LAN bridge rejects a clear bearer.
	PrepareLocal func(*http.Request) *http.Request
	Subscribe    func() (<-chan remote.StreamEvent, func())
	// Snapshot is the live lane state. It is sent inside a relay_gap event
	// when the local backlog had to drop events while the relay was down.
	Snapshot func() []remote.LaneSnapshot
}

// Status is the view shown in the IDE. It contains no secrets.
type Status struct {
	Enabled    bool   `json:"enabled"`
	LoggedIn   bool   `json:"loggedIn"`
	Email      string `json:"email"`
	Role       string `json:"role"`
	BaseURL    string `json:"baseUrl"`
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Linked     bool   `json:"linked"`
	Online     bool   `json:"online"`
	LastError  string `json:"lastError"`
	E2E        bool   `json:"e2e"`
}

// LinkCode is a short-lived pairing code rendered as text and QR.
type LinkCode struct {
	Code      string `json:"code"`
	ExpiresAt string `json:"expiresAt"`
	URI       string `json:"uri"`
	QRDataURL string `json:"qrDataUrl"`
}

// Client keeps one outbound WebSocket to the relay and serves the local
// bridge to the selected phone.
type Client struct {
	opt Options

	mu       sync.Mutex
	cfg      Config
	access   string
	accessAt time.Time
	keys     *relaywire.KeyPair
	peer     [32]byte
	hasPeer  bool
	online   bool
	lastErr  string

	started bool
	cancel  context.CancelFunc
	// linkCancel encerra o único poller de código de vínculo em andamento.
	linkCancel context.CancelFunc
	// linkPollEvery só é alterado por testes, antes do primeiro poller.
	linkPollEvery time.Duration
	// lastEventAt (UnixNano) é o último evento enfileirado na sessão atual.
	lastEventAt atomic.Int64
	ring        *eventRing
	http        *http.Client
	refreshMu   sync.Mutex

	rpcMu     sync.Mutex
	rpcSeen   map[string]struct{}
	rpcOrder  []string
	rpcMaxSeq uint64
}

// Load reads the config and prepares the client. It does not dial the network.
func Load(opt Options) (*Client, error) {
	if opt.ConfigPath == "" {
		opt.ConfigPath = DefaultPath()
	}
	cfg, err := load(opt.ConfigPath)
	if err != nil {
		return nil, err
	}
	c := &Client{
		opt:  opt,
		cfg:  cfg,
		ring: newRing(),
		http: &http.Client{Timeout: 20 * time.Second},
	}
	if err := c.loadKeys(); err != nil {
		return nil, err
	}
	return c, nil
}

// Start dials the relay when remote access was left enabled.
func (c *Client) Start() {
	if c == nil {
		return
	}
	c.mu.Lock()
	on := c.cfg.Enabled && c.cfg.DeviceToken != ""
	c.mu.Unlock()
	if on {
		c.ensureLoop()
	}
}

// Stop closes the socket.
func (c *Client) Stop() {
	if c == nil {
		return
	}
	c.stopLinkPoll()
	c.stopLoop()
}

// Status snapshots the UI state.
func (c *Client) Status() Status {
	if c == nil {
		return Status{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusLocked()
}

func (c *Client) statusLocked() Status {
	return Status{
		Enabled:    c.cfg.Enabled,
		LoggedIn:   c.cfg.RefreshToken != "",
		Email:      c.cfg.Email,
		Role:       c.cfg.Role,
		BaseURL:    c.cfg.BaseURL,
		DeviceID:   c.cfg.DeviceID,
		DeviceName: c.cfg.DeviceName,
		Linked:     c.cfg.DeviceToken != "",
		Online:     c.online,
		LastError:  c.lastErr,
		E2E:        c.hasPeer && c.cfg.DeviceToken != "",
	}
}

// Login stores a refresh token. The password is not written to disk.
func (c *Client) Login(ctx context.Context, baseURL, email, password string) (Status, error) {
	base, err := normalizeBase(baseURL)
	if err != nil {
		return c.Status(), err
	}
	if err := c.ensureKeys(); err != nil {
		return c.Status(), err
	}
	var out tokenResponse
	if err := c.do(ctx, http.MethodPost, base, "/api/v1/auth/login", "", map[string]string{
		"email": email, "password": password,
	}, &out); err != nil {
		c.setErr(err)
		return c.Status(), err
	}
	c.mu.Lock()
	c.cfg.BaseURL = base
	c.cfg.Email = out.Account.Email
	c.cfg.Role = out.Account.Role
	c.cfg.RefreshToken = out.RefreshToken
	c.access = out.AccessToken
	c.accessAt = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	c.lastErr = ""
	err = save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	if err != nil {
		return c.Status(), err
	}
	return c.Status(), nil
}

// ChangePassword updates the signed-in account password and adopts the new session tokens.
func (c *Client) ChangePassword(ctx context.Context, current, next string) (Status, error) {
	var out tokenResponse
	if err := c.authPost(ctx, "/api/v1/auth/password", map[string]string{
		"currentPassword": current,
		"newPassword":     next,
	}, &out); err != nil {
		return c.Status(), err
	}
	c.mu.Lock()
	c.cfg.RefreshToken = out.RefreshToken
	if out.Account.Email != "" {
		c.cfg.Email = out.Account.Email
	}
	if out.Account.Role != "" {
		c.cfg.Role = out.Account.Role
	}
	c.access = out.AccessToken
	c.accessAt = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	c.lastErr = ""
	err := save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	if err != nil {
		return c.Status(), err
	}
	return c.Status(), nil
}

// CreateAccount creates a new member account on the relay (requires owner role).
func (c *Client) CreateAccount(ctx context.Context, email, password string) error {
	return c.authPost(ctx, "/api/v1/accounts", map[string]string{
		"email":    strings.TrimSpace(email),
		"password": password,
	}, nil)
}

// Logout revokes the user session and disables the socket. The device
// credential is kept so the same PC can be enabled again without re-pairing.
func (c *Client) Logout(ctx context.Context) (Status, error) {
	c.mu.Lock()
	c.stopLinkPollLocked()
	base, refresh := c.cfg.BaseURL, c.cfg.RefreshToken
	c.cfg.RefreshToken = ""
	c.cfg.Role = ""
	c.cfg.Enabled = false
	c.access = ""
	c.online = false
	err := save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	c.stopLoop()
	if refresh != "" && base != "" {
		_ = c.do(ctx, http.MethodPost, base, "/api/v1/auth/logout", "", map[string]string{"refreshToken": refresh}, nil)
	}
	if err != nil {
		return c.Status(), err
	}
	return c.Status(), nil
}

// SetEnabled turns the outbound tunnel on or off.
func (c *Client) SetEnabled(ctx context.Context, on bool) (Status, error) {
	if on {
		if err := c.ensureKeys(); err != nil {
			return c.Status(), err
		}
		c.mu.Lock()
		linked := c.cfg.DeviceToken != ""
		c.mu.Unlock()
		if !linked {
			if err := c.registerDevice(ctx); err != nil {
				c.setErr(err)
				return c.Status(), err
			}
		}
	}
	c.mu.Lock()
	c.cfg.Enabled = on
	if !on {
		c.online = false
	}
	c.lastErr = ""
	err := save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	if err != nil {
		return c.Status(), err
	}
	if on {
		c.ensureLoop()
	} else {
		c.stopLoop()
	}
	return c.Status(), nil
}

// CreateQRLogin asks the relay for a short-lived one-time QR login ticket so the phone
// can sign in to the same relay account with a single scan (no typing URL, email, or password).
func (c *Client) CreateQRLogin(ctx context.Context) (LinkCode, error) {
	c.mu.Lock()
	base := c.cfg.BaseURL
	c.mu.Unlock()
	if strings.TrimSpace(base) == "" {
		return LinkCode{}, errors.New("faça login no relay primeiro")
	}
	var out struct {
		Ticket    string `json:"ticket"`
		ExpiresAt string `json:"expiresAt"`
		URI       string `json:"uri"`
	}
	if err := c.authPost(ctx, "/api/v1/auth/qr-ticket", map[string]string{}, &out); err != nil {
		return LinkCode{}, err
	}
	uri := strings.TrimSpace(out.URI)
	if uri == "" || strings.Contains(uri, "relay=&") {
		uri = "hivemind://qr-login?relay=" + url.QueryEscape(base) + "&ticket=" + url.QueryEscape(out.Ticket)
	}
	qr, err := remote.QRDataURL(uri, 280)
	if err != nil {
		return LinkCode{}, err
	}
	return LinkCode{Code: "QR-LOGIN", ExpiresAt: out.ExpiresAt, URI: uri, QRDataURL: qr}, nil
}

// CreateLinkCode asks the relay for a code the phone confirms.
func (c *Client) CreateLinkCode(ctx context.Context) (LinkCode, error) {
	if err := c.ensureKeys(); err != nil {
		return LinkCode{}, err
	}
	c.mu.Lock()
	if c.cfg.DeviceToken != "" {
		c.mu.Unlock()
		return LinkCode{}, errors.New("esta IDE já está vinculada; desvincule antes de gerar outro código")
	}
	name := c.deviceNameLocked()
	pub := c.keys.PublicB64()
	c.mu.Unlock()
	var out linkResponse
	if err := c.authPost(ctx, "/api/v1/link-codes", map[string]string{
		"role": "ide", "name": name, "publicKey": pub,
	}, &out); err != nil {
		return LinkCode{}, err
	}
	qr, err := remote.QRDataURL(out.URI, 280)
	if err != nil {
		return LinkCode{}, err
	}
	c.startLinkPoll(out.Code)
	return LinkCode{Code: out.Code, ExpiresAt: out.ExpiresAt, URI: out.URI, QRDataURL: qr}, nil
}

// ClaimLinkCode confirms a code created on the phone.
func (c *Client) ClaimLinkCode(ctx context.Context, code string) (Status, error) {
	if err := c.ensureKeys(); err != nil {
		return c.Status(), err
	}
	code = relaywire.NormalizeCode(code)
	if code == "" {
		return c.Status(), errors.New("informe o código")
	}
	c.mu.Lock()
	if c.cfg.DeviceToken != "" {
		c.mu.Unlock()
		return c.Status(), errors.New("esta IDE já está vinculada")
	}
	name := c.deviceNameLocked()
	pub := c.keys.PublicB64()
	c.mu.Unlock()
	var out struct {
		DeviceToken string     `json:"deviceToken"`
		Device      deviceJSON `json:"device"`
	}
	if err := c.authPost(ctx, "/api/v1/link-codes/"+url.PathEscape(code)+"/confirm", map[string]string{
		"publicKey": pub, "name": name,
	}, &out); err != nil {
		c.setErr(err)
		return c.Status(), err
	}
	if err := c.adopt(out.DeviceToken, out.Device); err != nil {
		return c.Status(), err
	}
	return c.Status(), nil
}

// Unlink revokes this IDE on the relay and drops the local credential.
func (c *Client) Unlink(ctx context.Context) (Status, error) {
	c.mu.Lock()
	id := c.cfg.DeviceID
	c.mu.Unlock()
	if id != "" {
		err := c.authPost(ctx, "/api/v1/devices/"+url.PathEscape(id)+"/revoke", map[string]string{}, nil)
		if err != nil && !errors.Is(err, errNotFound) {
			c.setErr(err)
			return c.Status(), err
		}
	}
	c.mu.Lock()
	c.stopLinkPollLocked()
	c.cfg.DeviceID = ""
	c.cfg.DeviceToken = ""
	c.cfg.PeerPublicKey = ""
	c.cfg.Enabled = false
	c.hasPeer = false
	c.peer = [32]byte{}
	c.online = false
	c.lastErr = ""
	err := save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	c.stopLoop()
	if err != nil {
		return c.Status(), err
	}
	return c.Status(), nil
}

func (c *Client) registerDevice(ctx context.Context) error {
	c.mu.Lock()
	name := c.deviceNameLocked()
	pub := ""
	if c.keys != nil {
		pub = c.keys.PublicB64()
	}
	c.mu.Unlock()
	var out struct {
		DeviceToken string     `json:"deviceToken"`
		Device      deviceJSON `json:"device"`
	}
	if err := c.authPost(ctx, "/api/v1/devices", map[string]string{"name": name, "publicKey": pub}, &out); err != nil {
		return err
	}
	return c.adopt(out.DeviceToken, out.Device)
}

func (c *Client) adopt(token string, dev deviceJSON) error {
	return c.adoptWhile(context.Background(), token, dev)
}

// adoptWhile só grava a credencial se ctx ainda valer. A checagem é feita com
// c.mu preso, como o cancelamento do poller, para um não passar pelo outro.
func (c *Client) adoptWhile(ctx context.Context, token string, dev deviceJSON) error {
	if token == "" || dev.ID == "" {
		return errors.New("o relay não devolveu a credencial da IDE")
	}
	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return err
	}
	c.cfg.DeviceID = dev.ID
	c.cfg.DeviceToken = token
	if dev.Name != "" {
		c.cfg.DeviceName = dev.Name
	}
	if dev.AppPublicKey != "" {
		c.cfg.PeerPublicKey = dev.AppPublicKey
		if pub, err := relaywire.ParseKey(dev.AppPublicKey); err == nil {
			c.peer = pub
			c.hasPeer = true
		}
	}
	c.lastErr = ""
	err := save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	return err
}

// Intervalo e duração do polling do código de vínculo. Há no máximo um poller
// vivo por Client.
const (
	pollLinkInterval = time.Second
	pollLinkMaxWait  = 10 * time.Minute
)

// startLinkPoll troca o poller atual pelo do código novo. Antes cada
// CreateLinkCode deixava um poller órfão batendo no relay por até 10 minutos.
func (c *Client) startLinkPoll(code string) {
	ctx, cancel := context.WithTimeout(context.Background(), pollLinkMaxWait)
	c.mu.Lock()
	c.stopLinkPollLocked()
	c.linkCancel = cancel
	c.mu.Unlock()
	go func() {
		defer cancel()
		c.pollLink(ctx, code)
	}()
}

func (c *Client) stopLinkPoll() {
	c.mu.Lock()
	c.stopLinkPollLocked()
	c.mu.Unlock()
}

func (c *Client) stopLinkPollLocked() {
	if c.linkCancel != nil {
		c.linkCancel()
		c.linkCancel = nil
	}
}

func (c *Client) pollLink(ctx context.Context, code string) {
	for ctx.Err() == nil {
		c.mu.Lock()
		taken := c.cfg.DeviceToken != ""
		c.mu.Unlock()
		if taken {
			return
		}
		var out linkResponse
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := c.authGet(reqCtx, "/api/v1/link-codes/"+url.PathEscape(code), &out)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil && out.Status == "ready" && out.DeviceToken != "" {
			// Cancelado por um código mais novo, Unlink, Logout ou Stop, uma
			// resposta que chegou junto não pode mais vincular nem conectar.
			_ = c.adoptWhile(ctx, out.DeviceToken, deviceJSON{
				ID: out.DeviceID, Name: out.Name, AppPublicKey: out.AppPublicKey, IdePublicKey: out.IdePublicKey,
			})
			c.mu.Lock()
			enabled := c.cfg.Enabled
			c.mu.Unlock()
			if enabled {
				c.ensureLoopWhile(ctx)
			}
			return
		}
		if err == nil && out.Status == "expired" {
			c.setErr(errors.New("código de vínculo expirado"))
			return
		}
		every := c.linkPollEvery
		if every <= 0 {
			every = pollLinkInterval
		}
		timer := time.NewTimer(every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *Client) ensureLoop() { c.ensureLoopWhile(context.Background()) }

// ensureLoopWhile liga a conexão se valid ainda valer (ver adoptWhile).
func (c *Client) ensureLoopWhile(valid context.Context) {
	c.mu.Lock()
	if c.started || valid.Err() != nil {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.started = true
	sub := c.opt.Subscribe
	c.mu.Unlock()
	if sub != nil {
		ch, unsub := sub()
		go c.consume(ctx, ch, unsub)
	}
	go c.loop(ctx)
}

func (c *Client) stopLoop() {
	c.mu.Lock()
	cancel := c.cancel
	c.cancel = nil
	c.started = false
	c.online = false
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Client) consume(ctx context.Context, ch <-chan remote.StreamEvent, unsub func()) {
	defer unsub()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			c.ring.add(ev)
		}
	}
}

func (c *Client) loop(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		enabled := c.cfg.Enabled && c.cfg.DeviceToken != ""
		c.mu.Unlock()
		if !enabled {
			select {
			case <-ctx.Done():
				return
			case <-time.After(400 * time.Millisecond):
			}
			continue
		}
		started := time.Now()
		err := c.session(ctx)
		c.setOnline(false)
		if time.Since(started) > 10*time.Second {
			backoff = time.Second
		}
		if err != nil && ctx.Err() == nil {
			c.setErr(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// wsDialTimeout limita o handshake do WebSocket com o relay.
const wsDialTimeout = 20 * time.Second

// eventLossWindow cobre o tempo que uma conexão morta leva para ser percebida
// (leitura de 70 s + escrita de 20 s). Um evento enfileirado dentro dessa
// janela antes de a sessão cair pode não ter chegado ao relay.
const eventLossWindow = 2 * time.Minute

func (c *Client) session(ctx context.Context) error {
	c.mu.Lock()
	base := c.cfg.BaseURL
	token := c.cfg.DeviceToken
	deviceID := c.cfg.DeviceID
	pub := ""
	if c.keys != nil {
		pub = c.keys.PublicB64()
	}
	c.mu.Unlock()
	wsURL, err := wsURL(base)
	if err != nil {
		return err
	}
	// O dial não tinha prazo próprio: um relay que aceita o TCP e não responde
	// ao handshake prendia o laço de reconexão indefinidamente.
	dialCtx, dialCancel := context.WithTimeout(ctx, wsDialTimeout)
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
	})
	dialCancel()
	if err != nil {
		return err
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(12 << 20)

	helloPayload, _ := json.Marshal(relaywire.Hello{PublicKey: pub})
	if err := writeConn(ctx, conn, relaywire.Envelope{
		V: 1, ID: "hello", Type: relaywire.TypeHello, Role: relaywire.RoleIDE, DeviceID: deviceID, Payload: helloPayload,
	}); err != nil {
		return err
	}

	send := make(chan []byte, 32)
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 2)
	var writeLost atomic.Bool
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		err := writeLoop(sessionCtx, conn, send, func() { writeLost.Store(true) })
		cancel()
		errc <- err
	}()

	env, err := readConn(sessionCtx, conn)
	if err != nil {
		return err
	}
	if env.Type == relaywire.TypeError {
		return errors.New(errorMessage(env))
	}
	if env.Type != relaywire.TypeHelloOK {
		return fmt.Errorf("handshake: %s", env.Type)
	}
	var okBody relaywire.HelloOK
	_ = json.Unmarshal(env.Payload, &okBody)
	if okBody.PeerPublicKey != "" {
		_ = c.rememberPeer(okBody.PeerPublicKey)
	}
	c.setOnline(true)
	c.setErr(nil)

	c.lastEventAt.Store(0)
	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		c.flush(sessionCtx, send)
		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-c.ring.notify:
				c.flush(sessionCtx, send)
			}
		}
	}()
	// Ao sair, o que o flush já tirou do anel mas não chegou ao relay estaria
	// perdido sem aviso: quadro parado no canal de envio, escrita que falhou
	// ou evento recém-escrito num socket que já estava morto (o salto até o
	// relay não tem confirmação). Marca o anel para a próxima sessão abrir com
	// relay_gap + snapshot.
	defer func() {
		cancel()
		<-flushDone
		<-writeDone
		last := c.lastEventAt.Load()
		recent := last != 0 && time.Since(time.Unix(0, last)) < eventLossWindow
		if writeLost.Load() || len(send) > 0 || recent {
			c.ring.markGap()
		}
	}()

	rpcSem := make(chan struct{}, 12)
	for {
		env, err := readConn(sessionCtx, conn)
		if err != nil {
			return err
		}
		switch env.Type {
		case relaywire.TypePing:
			_ = enqueue(sessionCtx, send, relaywire.Envelope{V: 1, ID: env.ID, Type: relaywire.TypePong, DeviceID: deviceID})
		case relaywire.TypePeerKey:
			var notice relaywire.PeerKeyNotice
			if json.Unmarshal(env.Payload, &notice) == nil && notice.PublicKey != "" {
				_ = c.rememberPeer(notice.PublicKey)
				c.flush(sessionCtx, send)
			}
		case relaywire.TypeRPC:
			envCopy := env
			select {
			case rpcSem <- struct{}{}:
				go func() {
					defer func() { <-rpcSem }()
					c.handleRPC(sessionCtx, send, envCopy)
				}()
			case <-sessionCtx.Done():
				return sessionCtx.Err()
			}
		case relaywire.TypeError:
			c.setErr(errors.New(errorMessage(env)))
		}
		select {
		case err := <-errc:
			return err
		default:
		}
	}
}

func (c *Client) handleRPC(ctx context.Context, send chan []byte, env relaywire.Envelope) {
	// Roda em goroutine própria: sem este recover um pânico aqui encerraria a IDE.
	defer func() {
		if rec := recover(); rec != nil {
			c.replyErr(ctx, send, env.ID, relaywire.CodeInternal, "falha interna ao tratar o RPC")
		}
	}()
	peer, keys, ok := c.crypto()
	if !ok || env.Enc != relaywire.EncNaClBox {
		c.replyErr(ctx, send, env.ID, relaywire.CodeKeysMissing, "ainda não há chave do app")
		return
	}
	var req relaywire.RPCRequest
	if err := keys.OpenJSON(peer, env.Payload, &req); err != nil {
		c.replyErr(ctx, send, env.ID, relaywire.CodeDecryptFailed, "não foi possível abrir a mensagem")
		return
	}
	if code, msg := c.checkRPCReplay(env, req); code != "" {
		c.replyErr(ctx, send, env.ID, code, msg)
		return
	}
	result := c.callBridge(ctx, req)
	raw, err := keys.SealJSON(peer, result)
	if err != nil {
		c.replyErr(ctx, send, env.ID, relaywire.CodeInternal, "falha ao cifrar a resposta")
		return
	}
	_ = enqueue(ctx, send, relaywire.Envelope{
		V: 1, ID: env.ID, Type: relaywire.TypeRPCResult, DeviceID: env.DeviceID, Enc: relaywire.EncNaClBox, Payload: raw,
	})
}

const maxRPCReplayEntries = 1024

func (c *Client) checkRPCReplay(env relaywire.Envelope, req relaywire.RPCRequest) (code, msg string) {
	if req.IssuedAtUnix > 0 {
		delta := time.Now().Unix() - req.IssuedAtUnix
		if delta < -90 || delta > 90 {
			return relaywire.CodeExpired, "requisição RPC fora da janela de tempo"
		}
	}
	var box relaywire.BoxPayload
	_ = json.Unmarshal(env.Payload, &box)

	var seenKeys []string
	if box.Nonce != "" {
		seenKeys = append(seenKeys, "box:"+box.Nonce)
	}
	if req.Nonce != "" {
		seenKeys = append(seenKeys, "req:"+req.Nonce)
	}
	if req.Seq > 0 {
		seenKeys = append(seenKeys, "seq:"+strconv.FormatUint(req.Seq, 10))
	}

	c.rpcMu.Lock()
	defer c.rpcMu.Unlock()
	if req.Seq > 0 && c.rpcMaxSeq > maxRPCReplayEntries && req.Seq <= c.rpcMaxSeq-maxRPCReplayEntries {
		return relaywire.CodeConflict, "replay de RPC detectado"
	}
	for _, k := range seenKeys {
		if _, exists := c.rpcSeen[k]; exists {
			return relaywire.CodeConflict, "replay de RPC detectado"
		}
	}
	if c.rpcSeen == nil {
		c.rpcSeen = make(map[string]struct{}, 64)
	}
	for _, k := range seenKeys {
		c.rpcSeen[k] = struct{}{}
		c.rpcOrder = append(c.rpcOrder, k)
	}
	for len(c.rpcOrder) > maxRPCReplayEntries {
		oldest := c.rpcOrder[0]
		c.rpcOrder = c.rpcOrder[1:]
		delete(c.rpcSeen, oldest)
	}
	if req.Seq > c.rpcMaxSeq {
		c.rpcMaxSeq = req.Seq
	}
	return "", ""
}

func (c *Client) callBridge(ctx context.Context, req relaywire.RPCRequest) (result relaywire.RPCResult) {
	// Um pânico no handler local (ou na montagem da requisição) não pode
	// derrubar o processo da IDE: vira um 500 para o app.
	defer func() {
		if rec := recover(); rec != nil {
			result = rpcResult(http.StatusInternalServerError, `{"error":"falha interna no bridge local"}`)
		}
	}()
	if !relaywire.AllowedRPC(req.Method, req.Path) {
		return rpcResult(http.StatusBadRequest, `{"error":"rota não tunelada pelo relay"}`)
	}
	if c.opt.Handler == nil {
		return rpcResult(http.StatusServiceUnavailable, `{"error":"bridge local indisponível"}`)
	}
	httpReq, err := buildBridgeRequest(ctx, req)
	if err != nil {
		return rpcResult(http.StatusBadRequest, `{"error":"requisição RPC malformada"}`)
	}
	if c.opt.PrepareLocal != nil {
		httpReq = c.opt.PrepareLocal(httpReq)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	rec := newBridgeRecorder(maxBridgeResponse)
	c.opt.Handler.ServeHTTP(rec, httpReq)
	if rec.overflow {
		return rpcResult(http.StatusRequestEntityTooLarge, `{"error":"resposta grande demais para o relay"}`)
	}
	resp := rec.body.Bytes()
	if len(resp) == 0 {
		resp = []byte("null")
	}
	return relaywire.RPCResult{Status: rec.status(), Body: json.RawMessage(resp)}
}

// maxBridgeResponse é o teto do corpo devolvido pelo bridge local a um RPC.
const maxBridgeResponse = 10 << 20

// buildBridgeRequest monta a requisição in-process a partir de um RPC do app.
// Method, Path e Query vêm do telefone (ou do relay): nada aqui pode entrar em
// pânico com entrada malformada. O método e o caminho são normalizados do mesmo
// jeito que relaywire.AllowedRPC os verifica, e a query é reescrita a partir
// dos valores já decodificados.
func buildBridgeRequest(ctx context.Context, req relaywire.RPCRequest) (*http.Request, error) {
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method != http.MethodGet && method != http.MethodPost {
		return nil, fmt.Errorf("método não suportado: %q", method)
	}
	path := strings.TrimSpace(req.Path)
	rawQuery := req.Query
	if i := strings.IndexByte(path, '?'); i >= 0 {
		inline := path[i+1:]
		path = path[:i]
		switch {
		case rawQuery == "":
			rawQuery = inline
		case inline != "":
			rawQuery = inline + "&" + rawQuery
		}
	}
	if !strings.HasPrefix(path, "/") {
		return nil, errors.New("caminho inválido")
	}
	for i := 0; i < len(path); i++ {
		if b := path[i]; b <= 0x20 || b == 0x7f {
			return nil, errors.New("caminho inválido")
		}
	}
	values, err := url.ParseQuery(strings.TrimPrefix(rawQuery, "?"))
	if err != nil {
		return nil, err
	}
	target := url.URL{Path: path, RawQuery: values.Encode()}
	var body io.Reader
	if len(req.Body) > 0 && string(req.Body) != "null" {
		body = bytes.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, err
	}
	// Mesmos campos que um servidor preencheria; o endereço é o de documentação
	// (RFC 5737), como o salto in-process sempre usou.
	if httpReq.Body == nil {
		httpReq.Body = http.NoBody
	}
	httpReq.RequestURI = target.RequestURI()
	httpReq.Host = "example.com"
	httpReq.RemoteAddr = "192.0.2.1:1234"
	return httpReq, nil
}

// bridgeRecorder captura a resposta do handler local sem depender de
// net/http/httptest em código de produção. O corpo é limitado: o que passar do
// teto é descartado e a resposta vira 413.
type bridgeRecorder struct {
	header   http.Header
	body     bytes.Buffer
	code     int
	limit    int
	overflow bool
}

func newBridgeRecorder(limit int) *bridgeRecorder {
	return &bridgeRecorder{header: make(http.Header), limit: limit}
}

func (r *bridgeRecorder) Header() http.Header { return r.header }

func (r *bridgeRecorder) WriteHeader(status int) {
	if r.code == 0 {
		r.code = status
	}
}

func (r *bridgeRecorder) Write(p []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	if r.overflow {
		return len(p), nil
	}
	if r.body.Len()+len(p) > r.limit {
		r.overflow = true
		r.body.Reset()
		return len(p), nil
	}
	return r.body.Write(p)
}

// Flush existe só para satisfazer http.Flusher; a resposta sai inteira no fim.
func (r *bridgeRecorder) Flush() {}

func (r *bridgeRecorder) status() int {
	if r.code == 0 {
		return http.StatusOK
	}
	return r.code
}

func (c *Client) flush(ctx context.Context, send chan []byte) {
	if _, _, ok := c.crypto(); !ok {
		return
	}
	items, gap := c.ring.drain()
	if gap {
		body := map[string]any{"reason": "backlog_truncated"}
		if c.opt.Snapshot != nil {
			body["lanes"] = c.opt.Snapshot()
		}
		raw, err := json.Marshal(body)
		if err == nil && !c.sendEvent(ctx, send, remote.StreamEvent{Type: "relay_gap", Data: raw}) {
			// A sessão caiu antes do aviso sair: o buraco continua valendo.
			c.ring.requeue(items)
			c.ring.markGap()
			return
		}
	}
	for i, ev := range items {
		if ctx.Err() != nil || !c.sendEvent(ctx, send, ev) {
			// Devolve ao anel o que não foi enfileirado; antes esses eventos
			// sumiam sem que o app soubesse.
			c.ring.requeue(items[i:])
			return
		}
	}
}

// sendEvent cifra e enfileira um evento. Devolve false só quando a sessão
// acabou antes do enfileiramento (o chamador devolve o evento ao anel).
func (c *Client) sendEvent(ctx context.Context, send chan []byte, ev remote.StreamEvent) bool {
	peer, keys, ok := c.crypto()
	if !ok {
		c.ring.add(ev)
		return true
	}
	raw, err := keys.SealJSON(peer, ev)
	if err != nil {
		return true
	}
	c.mu.Lock()
	id := c.cfg.DeviceID
	c.mu.Unlock()
	if enqueue(ctx, send, relaywire.Envelope{
		V: 1, ID: "ev", Type: relaywire.TypeEvent, DeviceID: id, Enc: relaywire.EncNaClBox, Payload: raw,
	}) != nil {
		return false
	}
	c.lastEventAt.Store(time.Now().UnixNano())
	return true
}

func (c *Client) replyErr(ctx context.Context, send chan []byte, id, code, msg string) {
	raw, _ := json.Marshal(relaywire.ErrorBody{Code: code, Message: msg})
	c.mu.Lock()
	deviceID := c.cfg.DeviceID
	c.mu.Unlock()
	_ = enqueue(ctx, send, relaywire.Envelope{V: 1, ID: id, Type: relaywire.TypeError, DeviceID: deviceID, Payload: raw})
}

func (c *Client) crypto() ([32]byte, *relaywire.KeyPair, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasPeer || c.keys == nil {
		return [32]byte{}, nil, false
	}
	return c.peer, c.keys, true
}

func (c *Client) rememberPeer(b64 string) error {
	pub, err := relaywire.ParseKey(b64)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.peer = pub
	c.hasPeer = true
	c.cfg.PeerPublicKey = relaywire.EncodeKey(pub)
	err = save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	return err
}

func (c *Client) ensureKeys() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keys != nil {
		return nil
	}
	k, err := relaywire.NewKeyPair()
	if err != nil {
		return err
	}
	c.keys = k
	c.cfg.PublicKey = k.PublicB64()
	c.cfg.PrivateKey = encodePriv(k.Private)
	return save(c.opt.ConfigPath, c.cfg)
}

func (c *Client) loadKeys() error {
	if c.cfg.PublicKey == "" || c.cfg.PrivateKey == "" {
		return nil
	}
	pub, err := relaywire.ParseKey(c.cfg.PublicKey)
	if err != nil {
		return err
	}
	priv, err := relaywire.ParseKey(c.cfg.PrivateKey)
	if err != nil {
		return err
	}
	c.keys = &relaywire.KeyPair{Public: pub, Private: priv}
	if c.cfg.PeerPublicKey != "" {
		peer, err := relaywire.ParseKey(c.cfg.PeerPublicKey)
		if err != nil {
			return err
		}
		c.peer = peer
		c.hasPeer = true
	}
	return nil
}

func (c *Client) deviceNameLocked() string {
	if c.cfg.DeviceName != "" {
		return c.cfg.DeviceName
	}
	name, err := os.Hostname()
	if err != nil || strings.TrimSpace(name) == "" {
		return "HiveMind IDE"
	}
	return name
}

func (c *Client) authPost(ctx context.Context, path string, in any, out any) error {
	tok, base, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, base, path, tok, in, out)
}

func (c *Client) authGet(ctx context.Context, path string, out any) error {
	tok, base, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodGet, base, path, tok, nil, out)
}

func (c *Client) accessToken(ctx context.Context) (string, string, error) {
	c.mu.Lock()
	base := c.cfg.BaseURL
	refresh := c.cfg.RefreshToken
	access := c.access
	exp := c.accessAt
	c.mu.Unlock()
	if base == "" || refresh == "" {
		return "", "", errors.New("entre na conta do relay")
	}
	if access != "" && time.Until(exp) > 30*time.Second {
		return access, base, nil
	}
	// One refresh at a time. The relay revokes the session if an already
	// rotated refresh token is presented again, so concurrent callers must
	// share the token produced by the first one.
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.mu.Lock()
	base = c.cfg.BaseURL
	refresh = c.cfg.RefreshToken
	access = c.access
	exp = c.accessAt
	c.mu.Unlock()
	if base == "" || refresh == "" {
		return "", "", errors.New("entre na conta do relay")
	}
	if access != "" && time.Until(exp) > 30*time.Second {
		return access, base, nil
	}
	var out tokenResponse
	if err := c.do(ctx, http.MethodPost, base, "/api/v1/auth/refresh", "", map[string]string{"refreshToken": refresh}, &out); err != nil {
		return "", "", err
	}
	c.mu.Lock()
	c.cfg.RefreshToken = out.RefreshToken
	c.access = out.AccessToken
	c.accessAt = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	err := save(c.opt.ConfigPath, c.cfg)
	c.mu.Unlock()
	if err != nil {
		return "", "", err
	}
	return out.AccessToken, base, nil
}

func (c *Client) do(ctx context.Context, method, base, path, token string, in any, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return httpFailure(res.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) setOnline(v bool) {
	c.mu.Lock()
	c.online = v
	c.mu.Unlock()
}

func (c *Client) setErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.lastErr = ""
		return
	}
	c.lastErr = err.Error()
}

type tokenResponse struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresIn    int    `json:"expiresIn"`
	Account      struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	} `json:"account"`
}

type deviceJSON struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	IdePublicKey string `json:"idePublicKey"`
	AppPublicKey string `json:"appPublicKey"`
}

type linkResponse struct {
	Code         string `json:"code"`
	ExpiresAt    string `json:"expiresAt"`
	URI          string `json:"uri"`
	Status       string `json:"status"`
	DeviceID     string `json:"deviceId"`
	DeviceToken  string `json:"deviceToken"`
	Name         string `json:"name"`
	IdePublicKey string `json:"idePublicKey"`
	AppPublicKey string `json:"appPublicKey"`
}

var errNotFound = errors.New("não encontrado")

func httpFailure(status int, raw []byte) error {
	var doc relaywire.APIError
	_ = json.Unmarshal(raw, &doc)
	msg := doc.Error.Message
	if msg == "" {
		msg = fmt.Sprintf("relay respondeu %d", status)
	}
	if status == http.StatusNotFound {
		return fmt.Errorf("%w: %s", errNotFound, msg)
	}
	return errors.New(msg)
}

func normalizeBase(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("URL do relay inválida")
	}
	host := u.Hostname()
	if u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return "", errors.New("um relay público exige https")
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func wsURL(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", errors.New("URL do relay inválida")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/ws"
	return u.String(), nil
}

func encodePriv(k [32]byte) string { return relaywire.EncodeKey(k) }

func rpcResult(status int, body string) relaywire.RPCResult {
	return relaywire.RPCResult{Status: status, Body: json.RawMessage(body)}
}

func errorMessage(env relaywire.Envelope) string {
	var eb relaywire.ErrorBody
	if json.Unmarshal(env.Payload, &eb) == nil && eb.Message != "" {
		return eb.Message
	}
	return "erro do relay"
}

func writeConn(ctx context.Context, conn *websocket.Conn, env relaywire.Envelope) error {
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return conn.Write(wctx, websocket.MessageText, b)
}

func readConn(ctx context.Context, conn *websocket.Conn) (relaywire.Envelope, error) {
	rctx, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	_, data, err := conn.Read(rctx)
	if err != nil {
		return relaywire.Envelope{}, err
	}
	var env relaywire.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return relaywire.Envelope{}, err
	}
	return env, nil
}

func enqueue(ctx context.Context, send chan []byte, env relaywire.Envelope) error {
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case send <- b:
		return nil
	}
}

// writeLoop escreve os quadros enfileirados. onLost é chamado quando um quadro
// já retirado do canal não pôde ser escrito.
func writeLoop(ctx context.Context, conn *websocket.Conn, send <-chan []byte, onLost func()) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case b, ok := <-send:
			if !ok {
				return nil
			}
			wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := conn.Write(wctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				if onLost != nil {
					onLost()
				}
				return err
			}
		}
	}
}

const ringCap = 512

type eventRing struct {
	mu        sync.Mutex
	items     []remote.StreamEvent
	notify    chan struct{}
	truncated bool
}

func newRing() *eventRing {
	return &eventRing{notify: make(chan struct{}, 1)}
}

func (r *eventRing) add(ev remote.StreamEvent) {
	r.mu.Lock()
	r.items = append(r.items, ev)
	if len(r.items) > ringCap {
		r.items = r.items[len(r.items)-ringCap:]
		r.truncated = true
	}
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

// requeue devolve ao início do anel eventos drenados que não foram enviados,
// preservando a ordem. Não sinaliza notify: a sessão que falhou está saindo e
// a próxima faz um flush ao conectar.
func (r *eventRing) requeue(items []remote.StreamEvent) {
	if len(items) == 0 {
		return
	}
	r.mu.Lock()
	merged := make([]remote.StreamEvent, 0, len(items)+len(r.items))
	merged = append(merged, items...)
	merged = append(merged, r.items...)
	if len(merged) > ringCap {
		merged = merged[len(merged)-ringCap:]
		r.truncated = true
	}
	r.items = merged
	r.mu.Unlock()
}

// markGap registra que eventos podem ter se perdido; o próximo flush envia
// relay_gap com o snapshot das lanes.
func (r *eventRing) markGap() {
	r.mu.Lock()
	r.truncated = true
	r.mu.Unlock()
}

func (r *eventRing) drain() ([]remote.StreamEvent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.items
	gap := r.truncated
	r.items = nil
	r.truncated = false
	return out, gap
}
