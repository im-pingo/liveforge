package gb28181

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/google/uuid"
	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/portalloc"
	"github.com/im-pingo/liveforge/pkg/sdp"

	sipmod "github.com/im-pingo/liveforge/module/sip"
)

const (
	cascadeRequestTimeout      = 5 * time.Second
	cascadeDefaultExpires      = time.Hour
	cascadeDefaultKeepalive    = time.Minute
	cascadeDefaultBackoff      = 2 * time.Second
	cascadeMaxBackoff          = 30 * time.Second
	cascadeKeepaliveFailLimit  = 3
	cascadeSessionCleanupLimit = 2 * time.Second
	// cascadeSourceStartupTimeout bounds how long a relay waits for its source
	// stream to announce H.264 video (for example while a freshly invited
	// downstream device sends its first PS packets).
	cascadeSourceStartupTimeout = 10 * time.Second
	cascadeSourcePollInterval   = 20 * time.Millisecond
)

// CascadeStatus reports the lower-level cascade registration state and
// counters. It is returned by GET /api/v1/gb28181/cascade.
type CascadeStatus struct {
	Enabled           bool                     `json:"enabled"`
	UpperSIPID        string                   `json:"upper_sip_id,omitempty"`
	UpperSIPAddr      string                   `json:"upper_sip_addr,omitempty"`
	UpperSIPDomain    string                   `json:"upper_sip_domain,omitempty"`
	LocalSIPID        string                   `json:"local_sip_id,omitempty"`
	ChannelPrefix     string                   `json:"channel_prefix,omitempty"`
	Registered        bool                     `json:"registered"`
	ExpiresAt         time.Time                `json:"expires_at"`
	LastRegisterAt    time.Time                `json:"last_register_at"`
	LastKeepaliveAt   time.Time                `json:"last_keepalive_at"`
	LastError         string                   `json:"last_error,omitempty"`
	ActiveSessions    int                      `json:"active_sessions"`
	Registrations     uint64                   `json:"registrations"`
	RegisterFailures  uint64                   `json:"register_failures"`
	Keepalives        uint64                   `json:"keepalives"`
	KeepaliveFailures uint64                   `json:"keepalive_failures"`
	Invites           uint64                   `json:"invites"`
	RelayFailures     uint64                   `json:"relay_failures"`
	Sessions          []CascadeSessionSnapshot `json:"sessions"`
}

// CascadeSessionSnapshot describes one active relay session from an upper
// platform to a downstream device channel.
type CascadeSessionSnapshot struct {
	UpperCallID string    `json:"upper_call_id"`
	ChannelID   string    `json:"channel_id"`
	DeviceID    string    `json:"device_id"`
	StreamKey   string    `json:"stream_key"`
	State       string    `json:"state"`
	StartedAt   time.Time `json:"started_at"`
	LastError   string    `json:"last_error,omitempty"`
}

// cascadeClient registers LiveForge as a GB28181 device on an upper platform,
// answers its catalog and control messages, and relays live media from local
// downstream devices to the upper platform.
type cascadeClient struct {
	cfg        config.GB28181CascadeConfig
	sipService sipmod.SIPService
	registry   *DeviceRegistry
	ports      *portalloc.PortAllocator
	handler    *handler
	module     *Module

	localID     string
	upperDomain string
	upperHost   string
	upperPort   int
	contactHost string
	contactPort int
	callID      string
	fromTag     string

	requestTimeout time.Duration
	initialBackoff time.Duration
	maxBackoff     time.Duration
	sourceTimeout  time.Duration
	now            func() time.Time

	mu              sync.Mutex
	registered      bool
	expiresAt       time.Time
	lastRegisterAt  time.Time
	lastKeepaliveAt time.Time
	lastError       string
	sessions        map[string]*cascadeSession
	byDownstream    map[string]*cascadeSession

	registerCSeq   atomic.Uint32
	keepaliveFails atomic.Int32
	keepaliveSN    atomic.Uint64

	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	started  atomic.Bool
	stopOnce sync.Once

	registrations     atomic.Uint64
	registerFailures  atomic.Uint64
	keepalives        atomic.Uint64
	keepaliveFailures atomic.Uint64
	invites           atomic.Uint64
	relayFailures     atomic.Uint64
}

// newCascadeClient validates the cascade configuration and builds the client.
// It returns (nil, nil) when cascading is disabled.
func newCascadeClient(
	cfg config.GB28181CascadeConfig,
	sipService sipmod.SIPService,
	registry *DeviceRegistry,
	h *handler,
	module *Module,
) (*cascadeClient, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if sipService == nil || registry == nil || h == nil || module == nil || h.ports == nil {
		return nil, errors.New("gb28181 cascade requires sip service, device registry and media ports")
	}
	upperHost, upperPort, err := splitCascadeUpperAddr(cfg.UpperSIPAddr)
	if err != nil {
		return nil, fmt.Errorf("gb28181 cascade upper_sip_addr: %w", err)
	}
	localID := strings.TrimSpace(cfg.LocalSIPID)
	if localID == "" {
		localID = strings.TrimSpace(sipService.ServerID())
	}
	if localID == "" {
		return nil, errors.New("gb28181 cascade requires cascade.local_sip_id or sip.server_id")
	}
	upperDomain := strings.TrimSpace(cfg.UpperSIPDomain)
	if upperDomain == "" {
		upperDomain = strings.TrimSpace(sipService.Domain())
	}
	if upperDomain == "" {
		upperDomain = upperHost
	}
	contactHost, contactPort := cascadeContactAddress(sipService.LocalAddr())
	if cfg.RegisterExpires <= 0 {
		cfg.RegisterExpires = cascadeDefaultExpires
	}
	if cfg.KeepaliveInterval <= 0 {
		cfg.KeepaliveInterval = cascadeDefaultKeepalive
	}
	return &cascadeClient{
		cfg:            cfg,
		sipService:     sipService,
		registry:       registry,
		ports:          h.ports,
		handler:        h,
		module:         module,
		localID:        localID,
		upperDomain:    upperDomain,
		upperHost:      upperHost,
		upperPort:      upperPort,
		contactHost:    contactHost,
		contactPort:    contactPort,
		callID:         uuid.NewString(),
		fromTag:        generateTag(),
		requestTimeout: cascadeRequestTimeout,
		initialBackoff: cascadeDefaultBackoff,
		maxBackoff:     cascadeMaxBackoff,
		sourceTimeout:  cascadeSourceStartupTimeout,
		now:            time.Now,
		sessions:       make(map[string]*cascadeSession),
		byDownstream:   make(map[string]*cascadeSession),
	}, nil
}

func splitCascadeUpperAddr(addr string) (string, int, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0, errors.New("upper_sip_addr is required")
	}
	if host, portText, err := net.SplitHostPort(addr); err == nil {
		host = strings.Trim(host, "[]")
		if host == "" {
			return "", 0, fmt.Errorf("invalid address %q", addr)
		}
		port, convErr := strconv.Atoi(portText)
		if convErr != nil || port <= 0 || port > 65535 {
			return "", 0, fmt.Errorf("invalid port in %q", addr)
		}
		return host, port, nil
	}
	host := strings.Trim(addr, "[]")
	if host == "" || strings.ContainsAny(host, " \t/") {
		return "", 0, fmt.Errorf("invalid address %q", addr)
	}
	return host, 5060, nil
}

func cascadeContactAddress(localAddr string) (string, int) {
	host, port := "", 5060
	if localAddr != "" {
		if parsedHost, portText, err := net.SplitHostPort(localAddr); err == nil {
			host = strings.Trim(parsedHost, "[]")
			if parsedPort, convErr := strconv.Atoi(portText); convErr == nil && parsedPort > 0 {
				port = parsedPort
			}
		} else {
			host = strings.Trim(localAddr, "[]")
		}
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = getLocalIP()
	}
	return host, port
}

// Start launches the registration and keepalive loop.
func (c *cascadeClient) Start() {
	if c == nil || !c.started.CompareAndSwap(false, true) {
		return
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
		c.run(c.ctx)
	}()
}

// Close stops the registration loop, tears down relay sessions and sends a
// best-effort unregister to the upper platform.
func (c *cascadeClient) Close() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
		if c.done != nil {
			select {
			case <-c.done:
			case <-time.After(cascadeSessionCleanupLimit):
			}
		}
		c.closeSessions()
		c.unregister()
	})
}

func (c *cascadeClient) closeSessions() {
	c.mu.Lock()
	sessions := make([]*cascadeSession, 0, len(c.sessions))
	for _, s := range c.sessions {
		sessions = append(sessions, s)
	}
	c.mu.Unlock()
	for _, s := range sessions {
		s.terminate(false)
	}
	for _, s := range sessions {
		select {
		case <-s.done:
		case <-time.After(cascadeSessionCleanupLimit):
		}
	}
}

func (c *cascadeClient) run(ctx context.Context) {
	backoff := c.initialBackoff
	if backoff <= 0 {
		backoff = cascadeDefaultBackoff
	}
	maxBackoff := c.maxBackoff
	if maxBackoff < backoff {
		maxBackoff = backoff
	}
	for {
		if ctx.Err() != nil {
			return
		}
		lifetime, err := c.register(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.registerFailures.Add(1)
			c.setLastError(fmt.Errorf("register: %w", err))
			slog.Warn("GB28181 cascade register failed", "module", "gb28181",
				"upper", c.cfg.UpperSIPID, "error", err, "retry_in", backoff)
			if !sleepContext(ctx, backoff) {
				return
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}
		backoff = c.initialBackoff
		if backoff <= 0 {
			backoff = cascadeDefaultBackoff
		}
		if !c.sessionLoop(ctx, lifetime) {
			return
		}
	}
}

// sessionLoop keeps a registration alive with keepalives until the refresh
// timer fires (returns true so the caller registers again) or the context is
// canceled (returns false).
func (c *cascadeClient) sessionLoop(ctx context.Context, lifetime time.Duration) bool {
	keepaliveInterval := c.cfg.KeepaliveInterval
	if keepaliveInterval <= 0 {
		keepaliveInterval = cascadeDefaultKeepalive
	}
	refresh := lifetime / 2
	if refresh < time.Second {
		refresh = time.Second
	}
	keepaliveTicker := time.NewTicker(keepaliveInterval)
	defer keepaliveTicker.Stop()
	refreshTimer := time.NewTimer(refresh)
	defer refreshTimer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-refreshTimer.C:
			return true
		case <-keepaliveTicker.C:
			if err := c.sendKeepalive(ctx); err != nil {
				if ctx.Err() != nil {
					return false
				}
				c.keepaliveFailures.Add(1)
				failures := c.keepaliveFails.Add(1)
				c.setLastError(fmt.Errorf("keepalive: %w", err))
				slog.Warn("GB28181 cascade keepalive failed", "module", "gb28181",
					"upper", c.cfg.UpperSIPID, "failures", failures, "error", err)
				if failures >= cascadeKeepaliveFailLimit {
					c.markUnregistered()
					return true
				}
				continue
			}
			c.keepaliveFails.Store(0)
			c.keepalives.Add(1)
			c.mu.Lock()
			c.lastKeepaliveAt = c.now()
			c.mu.Unlock()
		}
	}
}

func (c *cascadeClient) markUnregistered() {
	c.mu.Lock()
	c.registered = false
	c.mu.Unlock()
}

func (c *cascadeClient) setLastError(err error) {
	if c == nil || err == nil {
		return
	}
	c.mu.Lock()
	c.lastError = err.Error()
	c.mu.Unlock()
}

// register performs the REGISTER (with digest challenge handling) and records
// the granted lifetime.
func (c *cascadeClient) register(ctx context.Context) (time.Duration, error) {
	expires := int(c.cfg.RegisterExpires.Seconds())
	if expires <= 0 {
		expires = int(cascadeDefaultExpires.Seconds())
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	resp, err := c.bind(reqCtx, expires)
	if err != nil {
		return 0, err
	}
	if resp == nil {
		return 0, errors.New("no response to REGISTER")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("REGISTER rejected: %d %s", resp.StatusCode, resp.Reason)
	}
	granted := parseCascadeRegisterExpires(resp, expires)
	lifetime := time.Duration(granted) * time.Second
	if lifetime < time.Second {
		lifetime = time.Second
	}
	now := c.now()
	c.mu.Lock()
	c.registered = true
	c.lastRegisterAt = now
	c.expiresAt = now.Add(lifetime)
	c.lastError = ""
	c.mu.Unlock()
	c.keepaliveFails.Store(0)
	c.registrations.Add(1)
	slog.Info("GB28181 cascade registered", "module", "gb28181",
		"upper", c.cfg.UpperSIPID, "local_id", c.localID, "expires_s", granted)
	return lifetime, nil
}

// bind sends a REGISTER and answers one digest challenge when the upper
// platform requires authentication.
func (c *cascadeClient) bind(ctx context.Context, expires int) (*sip.Response, error) {
	resp, err := c.sendRegister(ctx, expires, "", "")
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, nil
	}
	if resp.StatusCode != 401 && resp.StatusCode != 407 {
		return resp, nil
	}
	challengeHeader, authHeader := "WWW-Authenticate", "Authorization"
	if resp.StatusCode == 407 {
		challengeHeader, authHeader = "Proxy-Authenticate", "Proxy-Authorization"
	}
	header := resp.GetHeader(challengeHeader)
	if header == nil {
		return nil, fmt.Errorf("%d response missing %s header", resp.StatusCode, challengeHeader)
	}
	params, ok := parseCascadeDigestChallenge(header.Value())
	if !ok {
		return nil, fmt.Errorf("invalid digest challenge: %q", header.Value())
	}
	uri := c.upperURI()
	authorization, ok := buildCascadeDigestAuthorization(c.localID, c.cfg.Password, "REGISTER", uri.String(), params)
	if !ok {
		return nil, errors.New("cannot build digest authorization from challenge")
	}
	return c.sendRegister(ctx, expires, authHeader, authorization)
}

func (c *cascadeClient) sendRegister(ctx context.Context, expires int, authHeader, authValue string) (*sip.Response, error) {
	uri := c.upperURI()
	req := sip.NewRequest(sip.REGISTER, uri)
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@%s>;tag=%s", c.localID, c.upperDomain, c.fromTag)))
	req.AppendHeader(sip.NewHeader("To", fmt.Sprintf("<sip:%s@%s>", c.localID, c.upperDomain)))
	callID := sip.CallIDHeader(c.callID)
	req.AppendHeader(&callID)
	seq := c.registerCSeq.Add(1)
	req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: sip.REGISTER})
	contact := net.JoinHostPort(c.contactHost, strconv.Itoa(c.contactPort))
	req.AppendHeader(sip.NewHeader("Contact", fmt.Sprintf("<sip:%s@%s>", c.localID, contact)))
	req.AppendHeader(sip.NewHeader("Expires", strconv.Itoa(expires)))
	req.AppendHeader(sip.NewHeader("Max-Forwards", "70"))
	req.AppendHeader(sip.NewHeader("User-Agent", "LiveForge"))
	if authHeader != "" && authValue != "" {
		req.AppendHeader(sip.NewHeader(authHeader, authValue))
	}
	return c.sipService.SendRequest(ctx, req)
}

func (c *cascadeClient) unregister() {
	c.mu.Lock()
	registered := c.registered
	c.registered = false
	c.mu.Unlock()
	if !registered {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.requestTimeout)
	defer cancel()
	resp, err := c.bind(ctx, 0)
	if err != nil {
		slog.Debug("GB28181 cascade unregister failed", "module", "gb28181", "error", err)
		return
	}
	if resp != nil && resp.StatusCode >= 300 {
		slog.Debug("GB28181 cascade unregister rejected", "module", "gb28181",
			"status", resp.StatusCode, "reason", resp.Reason)
	}
}

func (c *cascadeClient) sendKeepalive(ctx context.Context) error {
	body := BuildKeepaliveNotify(int(c.keepaliveSN.Add(1)), c.localID) // #nosec G115 -- per-process message counter, cannot reach MaxInt
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	return c.sendUpperMessage(reqCtx, body)
}

func (c *cascadeClient) sendUpperMessage(ctx context.Context, body []byte) error {
	req := sip.NewRequest(sip.MESSAGE, c.upperURI())
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@%s>;tag=%s", c.localID, c.upperDomain, generateTag())))
	req.AppendHeader(sip.NewHeader("To", fmt.Sprintf("<sip:%s@%s>", c.cfg.UpperSIPID, c.upperDomain)))
	req.AppendHeader(sip.NewHeader("Content-Type", "Application/MANSCDP+xml"))
	req.SetBody(body)
	resp, err := c.sipService.SendRequest(ctx, req)
	if err != nil {
		return err
	}
	if resp != nil && resp.StatusCode >= 300 {
		return fmt.Errorf("SIP %d %s", resp.StatusCode, resp.Reason)
	}
	return nil
}

func (c *cascadeClient) upperURI() sip.Uri {
	return sip.Uri{Scheme: "sip", User: c.cfg.UpperSIPID, Host: c.upperHost, Port: c.upperPort}
}

// isFromUpper authenticates a request as coming from the configured upper
// platform. The From user must be the upper SIP ID and, when upper_sip_addr
// is an IP literal, the packet source must be that IP as well, so a
// downstream device cannot impersonate the upper platform by forging From.
func (c *cascadeClient) isFromUpper(req *sip.Request) bool {
	if req == nil {
		return false
	}
	from := req.From()
	if from == nil || from.Address.User == "" || from.Address.User != c.cfg.UpperSIPID {
		return false
	}
	upperIP := net.ParseIP(c.upperHost)
	if upperIP == nil {
		// A DNS name cannot be compared without a lookup; rely on the SIP ID.
		return true
	}
	sourceIP := net.ParseIP(extractIP(req.Source()))
	return sourceIP != nil && sourceIP.Equal(upperIP)
}

func (c *cascadeClient) advertisesChannel(channelID string) bool {
	prefix := strings.TrimSpace(c.cfg.ChannelPrefix)
	if prefix == "" {
		return true
	}
	return strings.HasPrefix(channelID, prefix)
}

func (c *cascadeClient) advertisedChannels() []*Channel {
	channels := c.registry.AllChannels()
	out := make([]*Channel, 0, len(channels))
	seen := make(map[string]struct{}, len(channels))
	for _, ch := range channels {
		if ch == nil || ch.ChannelID == "" || !c.advertisesChannel(ch.ChannelID) {
			continue
		}
		if _, dup := seen[ch.ChannelID]; dup {
			continue
		}
		seen[ch.ChannelID] = struct{}{}
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChannelID < out[j].ChannelID })
	return out
}

// handleMessage claims MANSCDP messages sent by the upper platform: Catalog /
// DeviceInfo queries are answered from the local registry and DeviceControl
// commands are forwarded to the owning downstream device.
func (c *cascadeClient) handleMessage(req *sip.Request, tx sip.ServerTransaction, body []byte) bool {
	if c == nil || req == nil || tx == nil || len(body) == 0 || !c.isFromUpper(req) {
		return false
	}
	switch XMLRootElement(body) {
	case "Query":
		cmdType := ParseMessageType(body)
		switch cmdType {
		case "Catalog", "DeviceInfo":
		default:
			return false
		}
		query, err := ParseCatalogQuery(body)
		if err != nil {
			return false
		}
		_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
		go c.respondToQuery(query.SN, cmdType)
		return true
	case "Control":
		msg, err := ParseDeviceControl(body)
		if err != nil || msg.CmdType != "DeviceControl" {
			return false
		}
		_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
		go c.forwardDeviceControl(body, msg.DeviceID)
		return true
	}
	return false
}

func (c *cascadeClient) respondToQuery(sn int, cmdType string) {
	var body []byte
	switch cmdType {
	case "Catalog":
		body = BuildCatalogResponse(sn, c.localID, c.advertisedChannels())
	case "DeviceInfo":
		body = BuildDeviceInfoResponse(sn, c.localID, "LiveForge")
	default:
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.requestTimeout)
	defer cancel()
	if err := c.sendUpperMessage(ctx, body); err != nil {
		slog.Warn("GB28181 cascade query response failed", "module", "gb28181",
			"cmd", cmdType, "upper", c.cfg.UpperSIPID, "error", err)
	}
}

func (c *cascadeClient) forwardDeviceControl(body []byte, channelID string) {
	device, channel := c.registry.FindChannel(channelID)
	if device == nil || channel == nil || !c.advertisesChannel(channelID) {
		slog.Debug("GB28181 cascade DeviceControl ignored for unknown channel",
			"module", "gb28181", "channel", channelID)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.requestTimeout)
	defer cancel()
	if err := sendSIPMessage(ctx, c.sipService, device, channelID, body); err != nil {
		slog.Warn("GB28181 cascade DeviceControl forward failed", "module", "gb28181",
			"channel", channelID, "error", err)
	}
}

// handleInvite claims a video INVITE from the upper platform and answers it
// with a sendonly PS offer targeting a local relay session.
func (c *cascadeClient) handleInvite(req *sip.Request, tx sip.ServerTransaction) bool {
	if c == nil || req == nil || tx == nil || len(req.Body()) == 0 || !isGB28181VideoInvite(req) {
		return false
	}
	if !c.isFromUpper(req) {
		return false
	}
	claimServerTransaction(tx)
	to := req.To()
	from := req.From()
	if to == nil || from == nil {
		respondSIPError(tx, req, 400, "Bad Request")
		return true
	}
	channelID := to.Address.User
	device, channel := c.registry.FindChannel(channelID)
	if device == nil || channel == nil || !c.advertisesChannel(channelID) {
		respondSIPError(tx, req, 404, "Not Found")
		return true
	}
	offer, err := sdp.Parse(req.Body())
	if err != nil {
		respondSIPError(tx, req, 400, "Bad Request")
		return true
	}
	if !isLivePlaySession(offer) {
		// Playback and Download need the downstream recording, which cascade
		// relay does not proxy; only live Play is supported.
		respondSIPError(tx, req, 488, "Not Acceptable Here")
		return true
	}
	video := findVideoMedia(offer)
	if video == nil {
		respondSIPError(tx, req, 488, "Not Acceptable Here")
		return true
	}
	remote := broadcastRemoteAddr(offer, video, req.Source())
	if remote == nil || remote.Port >= 65535 {
		respondSIPError(tx, req, 488, "Not Acceptable Here")
		return true
	}
	// Upper platforms commonly filter relayed RTP by the SSRC they announced
	// in the GB28181 y= line, so reuse it; otherwise pick one and announce it.
	ssrc, ok := parseGBSSRC(req.Body())
	if !ok {
		if ssrc, err = randomCascadeSSRC(); err != nil {
			respondSIPError(tx, req, 500, "Internal Server Error")
			return true
		}
	}
	pair, err := c.ports.AllocateBoundUDPPair("udp", nil)
	if err != nil {
		slog.Error("GB28181 cascade port allocation failed", "module", "gb28181", "error", err)
		respondSIPError(tx, req, 500, "Internal Server Error")
		return true
	}
	localIP := getLocalIP()
	if localIP == "" || localIP == "0.0.0.0" {
		if addr, ok := pair.RTPConn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil {
			localIP = addr.IP.String()
		}
	}
	response := sip.NewResponseFromRequest(req, 200, "OK", buildCascadeAnswerSDP(localIP, pair.RTPPort, offer, ssrc))
	response.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	ensureResponseToTag(response)
	session := &cascadeSession{
		client:      c,
		upperCallID: getCallID(req),
		channelID:   channelID,
		deviceID:    device.DeviceID,
		streamKey:   fmt.Sprintf("%s/%s", c.module.handler.prefix, channelID),
		invite:      req,
		response:    response,
		pair:        pair,
		localPort:   pair.RTPPort,
		remote:      remote,
		ssrc:        ssrc,
		startedAt:   c.now(),
	}
	session.ctx, session.cancel = context.WithCancel(context.Background())
	session.done = make(chan struct{})
	session.setState("connecting")
	if err := tx.Respond(response); err != nil {
		closeBoundUDPPair(pair)
		c.ports.Free(pair.RTPPort, pair.RTCPPort)
		slog.Warn("GB28181 cascade INVITE answer failed", "module", "gb28181",
			"channel", channelID, "error", err)
		return true
	}
	c.trackSession(session)
	c.invites.Add(1)
	go session.run()
	slog.Info("GB28181 cascade INVITE accepted", "module", "gb28181",
		"channel", channelID, "device", device.DeviceID, "local_port", pair.RTPPort)
	return true
}

func (c *cascadeClient) trackSession(s *cascadeSession) {
	c.mu.Lock()
	c.sessions[s.upperCallID] = s
	c.mu.Unlock()
}

func (c *cascadeClient) removeSession(s *cascadeSession) {
	c.mu.Lock()
	if s.upperCallID != "" && c.sessions[s.upperCallID] == s {
		delete(c.sessions, s.upperCallID)
	}
	if s.downstreamID != "" && c.byDownstream[s.downstreamID] == s {
		delete(c.byDownstream, s.downstreamID)
	}
	c.mu.Unlock()
}

func (c *cascadeClient) attachDownstream(sessionID string, s *cascadeSession) {
	if sessionID == "" {
		return
	}
	c.mu.Lock()
	c.byDownstream[sessionID] = s
	c.mu.Unlock()
	s.mu.Lock()
	s.downstreamID = sessionID
	s.mu.Unlock()
}

func (c *cascadeClient) detachDownstream(sessionID string, s *cascadeSession) {
	if sessionID == "" {
		return
	}
	c.mu.Lock()
	if c.byDownstream[sessionID] == s {
		delete(c.byDownstream, sessionID)
	}
	c.mu.Unlock()
	s.mu.Lock()
	if s.downstreamID == sessionID {
		s.downstreamID = ""
	}
	s.mu.Unlock()
}

// handleUpperBye terminates the relay session whose dialog the upper platform
// ended. It reports whether the Call-ID belonged to a cascade session.
func (c *cascadeClient) handleUpperBye(callID string) bool {
	if c == nil || callID == "" {
		return false
	}
	c.mu.Lock()
	s := c.sessions[callID]
	c.mu.Unlock()
	if s == nil {
		return false
	}
	s.terminate(true)
	select {
	case <-s.done:
	case <-time.After(time.Second):
	}
	slog.Info("GB28181 cascade session ended by BYE", "module", "gb28181",
		"channel", s.channelID, "device", s.deviceID)
	return true
}

// handleDownstreamClosed terminates the relay session when its downstream
// media session ends locally (for example when the device sends BYE).
func (c *cascadeClient) handleDownstreamClosed(sessionID string) {
	if c == nil || sessionID == "" {
		return
	}
	c.mu.Lock()
	s := c.byDownstream[sessionID]
	c.mu.Unlock()
	if s == nil {
		return
	}
	s.terminate(false)
}

// Status returns a point-in-time cascade snapshot for the management API.
func (c *cascadeClient) Status() CascadeStatus {
	if c == nil {
		return CascadeStatus{Enabled: false, Sessions: []CascadeSessionSnapshot{}}
	}
	c.mu.Lock()
	status := CascadeStatus{
		Enabled:         true,
		UpperSIPID:      c.cfg.UpperSIPID,
		UpperSIPAddr:    c.cfg.UpperSIPAddr,
		UpperSIPDomain:  c.upperDomain,
		LocalSIPID:      c.localID,
		ChannelPrefix:   c.cfg.ChannelPrefix,
		Registered:      c.registered,
		ExpiresAt:       c.expiresAt,
		LastRegisterAt:  c.lastRegisterAt,
		LastKeepaliveAt: c.lastKeepaliveAt,
		LastError:       c.lastError,
		ActiveSessions:  len(c.sessions),
		Sessions:        make([]CascadeSessionSnapshot, 0, len(c.sessions)),
	}
	for _, s := range c.sessions {
		status.Sessions = append(status.Sessions, s.snapshot())
	}
	c.mu.Unlock()
	sort.Slice(status.Sessions, func(i, j int) bool {
		if status.Sessions[i].StartedAt.Equal(status.Sessions[j].StartedAt) {
			return status.Sessions[i].UpperCallID < status.Sessions[j].UpperCallID
		}
		return status.Sessions[i].StartedAt.Before(status.Sessions[j].StartedAt)
	})
	status.Registrations = c.registrations.Load()
	status.RegisterFailures = c.registerFailures.Load()
	status.Keepalives = c.keepalives.Load()
	status.KeepaliveFailures = c.keepaliveFailures.Load()
	status.Invites = c.invites.Load()
	status.RelayFailures = c.relayFailures.Load()
	return status
}

// --- cascade session ---

type cascadeSession struct {
	client      *cascadeClient
	upperCallID string
	channelID   string
	deviceID    string
	streamKey   string
	invite      *sip.Request
	response    *sip.Response
	pair        *portalloc.BoundUDPPair
	localPort   int
	remote      *net.UDPAddr
	ssrc        uint32
	startedAt   time.Time

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	peerEnded atomic.Bool
	canceled  atomic.Bool
	state     atomic.Value
	lastError atomic.Value
	byeOnce   sync.Once

	mu           sync.Mutex
	downstream   *MediaSession
	downstreamID string
	sender       *outboundMediaSession
}

func (s *cascadeSession) setState(state string) { s.state.Store(state) }

func (s *cascadeSession) stateString() string {
	value, _ := s.state.Load().(string)
	return value
}

func (s *cascadeSession) setError(err error) {
	if err == nil {
		return
	}
	s.lastError.Store(err.Error())
}

func (s *cascadeSession) errorString() string {
	value, _ := s.lastError.Load().(string)
	return value
}

func (s *cascadeSession) terminate(peerEnded bool) {
	if s == nil {
		return
	}
	if peerEnded {
		s.peerEnded.Store(true)
	} else {
		s.canceled.Store(true)
	}
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *cascadeSession) snapshot() CascadeSessionSnapshot {
	state := s.stateString()
	if state == "" {
		state = "connecting"
	}
	return CascadeSessionSnapshot{
		UpperCallID: s.upperCallID,
		ChannelID:   s.channelID,
		DeviceID:    s.deviceID,
		StreamKey:   s.streamKey,
		State:       state,
		StartedAt:   s.startedAt,
		LastError:   s.errorString(),
	}
}

func (s *cascadeSession) setDownstream(downstream *MediaSession) {
	if downstream == nil {
		return
	}
	s.mu.Lock()
	s.downstream = downstream
	s.mu.Unlock()
	id := downstream.Snapshot().ID
	if id == "" {
		return
	}
	s.client.attachDownstream(id, s)
	if downstream.Snapshot().Closed {
		s.terminate(false)
	}
	slog.Info("GB28181 cascade downstream invited", "module", "gb28181",
		"channel", s.channelID, "device", s.deviceID, "session", id)
}

func (s *cascadeSession) setSender(sender *outboundMediaSession) {
	s.mu.Lock()
	s.sender = sender
	s.mu.Unlock()
}

func (s *cascadeSession) run() {
	defer close(s.done)
	err := s.relay()
	switch {
	case s.peerEnded.Load():
		s.setState("stopped")
	case s.canceled.Load() || errors.Is(err, context.Canceled):
		s.setState("stopped")
	case err != nil:
		s.setError(err)
		s.setState("failed")
		if s.client != nil {
			s.client.relayFailures.Add(1)
			s.client.setLastError(fmt.Errorf("relay %s: %w", s.channelID, err))
		}
		slog.Warn("GB28181 cascade relay failed", "module", "gb28181",
			"channel", s.channelID, "device", s.deviceID, "error", err)
	default:
		s.setState("completed")
	}
	s.cleanup()
}

func (s *cascadeSession) relay() error {
	c := s.client
	device, channel := c.registry.FindChannel(s.channelID)
	if device == nil || channel == nil {
		return fmt.Errorf("cascade channel %s is no longer registered", s.channelID)
	}
	source, err := s.resolveSource(device)
	if err != nil {
		return err
	}
	sender, err := newOutboundMediaSessionFromBoundPair(source.stream, s.pair)
	if err != nil {
		return fmt.Errorf("cascade outbound media: %w", err)
	}
	if s.ssrc != 0 {
		// Use the SSRC announced in the answer SDP y= line.
		sender.ssrc = s.ssrc
	}
	sender.snapshot = source.snapshot
	if err := sender.configureAudio(); err != nil {
		sender.close()
		return err
	}
	if err := sender.admit(); err != nil {
		sender.close()
		return fmt.Errorf("cascade outbound subscriber admission: %w", err)
	}
	if err := sender.setRemote(s.remote); err != nil {
		sender.close()
		return err
	}
	s.setSender(sender)
	sender.start()
	s.setState("relaying")
	slog.Info("GB28181 cascade relay started", "module", "gb28181",
		"channel", s.channelID, "device", s.deviceID, "stream", s.streamKey)
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-sender.done:
		return nil
	}
}

// resolveSource reuses a locally published stream for the channel when one is
// already active, otherwise invites the downstream device first.
func (s *cascadeSession) resolveSource(device *Device) (gbOutboundMediaSource, error) {
	c := s.client
	if stream, ok := c.module.handler.hub.Find(s.streamKey); ok && stream.Publisher() != nil {
		if err := c.waitForSourceVideo(s.ctx, stream); err != nil {
			return gbOutboundMediaSource{}, err
		}
		return c.module.prepareGBOutboundMedia(s.ctx, s.streamKey)
	}
	downstream, err := c.module.invite.inviteStream(s.ctx, device, s.channelID, s.streamKey, nil)
	if err != nil {
		return gbOutboundMediaSource{}, fmt.Errorf("cascade downstream invite: %w", err)
	}
	s.setDownstream(downstream)
	if err = s.ctx.Err(); err != nil {
		return gbOutboundMediaSource{}, err
	}
	stream := downstream.Snapshot().Stream
	if stream == nil {
		return gbOutboundMediaSource{}, errors.New("cascade downstream session has no stream")
	}
	// The device only starts sending PS after the INVITE completes, so the
	// stream has no media description yet. Wait for real video first.
	if err = c.waitForSourceVideo(s.ctx, stream); err != nil {
		return gbOutboundMediaSource{}, err
	}
	source, err := c.module.prepareGBOutboundMedia(s.ctx, s.streamKey)
	if err != nil {
		return gbOutboundMediaSource{}, fmt.Errorf("cascade downstream media: %w", err)
	}
	return source, nil
}

// waitForSourceVideo blocks until stream is ready for viewers and has
// announced a video codec, the relay context ends, or the source startup
// timeout elapses.
func (c *cascadeClient) waitForSourceVideo(ctx context.Context, stream *core.Stream) error {
	timeout := c.sourceTimeout
	if timeout <= 0 {
		timeout = cascadeSourceStartupTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		snapshot, ok := stream.WaitForViewerStartup(waitCtx)
		if ok && snapshot.MediaInfo.VideoCodec != 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if waitCtx.Err() != nil {
			return fmt.Errorf("cascade source %s produced no video within %s", stream.Key(), timeout)
		}
		// The stream is ready with audio only; poll until video appears.
		sleepContext(waitCtx, cascadeSourcePollInterval)
	}
}

func (s *cascadeSession) cleanup() {
	s.mu.Lock()
	sender := s.sender
	s.sender = nil
	s.mu.Unlock()
	if sender != nil {
		sender.close()
	}
	if s.pair != nil {
		closeBoundUDPPair(s.pair)
	}
	s.closeDownstream()
	if !s.peerEnded.Load() {
		s.sendBYE()
	}
	if s.client != nil {
		if s.client.ports != nil && s.localPort > 0 {
			s.client.ports.Free(s.localPort, s.localPort+1)
		}
		s.client.removeSession(s)
	}
}

func (s *cascadeSession) closeDownstream() {
	s.mu.Lock()
	downstream := s.downstream
	s.downstream = nil
	s.mu.Unlock()
	if downstream == nil || s.client == nil || s.client.module == nil || s.client.module.handler == nil {
		return
	}
	if id := downstream.Snapshot().ID; id != "" {
		s.client.detachDownstream(id, s)
	}
	s.client.module.handler.closeSession(downstream, false)
}

func (s *cascadeSession) sendBYE() {
	if s.client == nil || s.client.sipService == nil {
		return
	}
	s.byeOnce.Do(func() {
		dialog := newUASDialog(s.invite, s.response)
		if dialog == nil {
			return
		}
		req := dialog.buildBYE()
		if req == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), dialogTerminationTimeout)
		defer cancel()
		if _, err := s.client.sipService.SendRequest(ctx, req); err != nil {
			slog.Debug("failed to send cascade BYE", "module", "gb28181",
				"channel", s.channelID, "device", s.deviceID, "error", err)
		}
	})
}

// --- helpers ---

func findVideoMedia(offer *sdp.SessionDescription) *sdp.MediaDescription {
	if offer == nil {
		return nil
	}
	var fallback *sdp.MediaDescription
	for _, media := range offer.Media {
		if media == nil || !strings.EqualFold(media.Type, "video") || !strings.EqualFold(media.Proto, "RTP/AVP") {
			continue
		}
		for _, pt := range media.Formats {
			if pt == 96 {
				return media
			}
		}
		if fallback == nil {
			fallback = media
		}
	}
	return fallback
}

// buildCascadeAnswerSDP answers an upper-platform live Play offer with a
// sendonly PS video stream, rejects offered audio (port 0), and announces the
// relay SSRC in the GB28181 y= line.
func buildCascadeAnswerSDP(localIP string, port int, offer *sdp.SessionDescription, ssrc uint32) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "v=0\r\no=- 0 0 IN IP4 %s\r\ns=Play\r\nc=IN IP4 %s\r\nt=0 0\r\n", localIP, localIP)
	fmt.Fprintf(&b, "m=video %d RTP/AVP 96\r\na=sendonly\r\na=rtpmap:96 PS/90000\r\n", port)
	if offer != nil {
		for _, media := range offer.Media {
			if media == nil || !strings.EqualFold(media.Type, "audio") {
				continue
			}
			pt := 8
			if len(media.Formats) > 0 {
				pt = media.Formats[0]
			}
			fmt.Fprintf(&b, "m=audio 0 RTP/AVP %d\r\n", pt)
		}
	}
	if ssrc != 0 {
		fmt.Fprintf(&b, "y=%010d\r\n", ssrc)
	}
	return []byte(b.String())
}

// isLivePlaySession reports whether the SDP session name requests live video.
// GB/T 28181 uses s=Play for live, s=Playback and s=Download for recordings;
// other or empty names are treated as live for compatibility.
func isLivePlaySession(offer *sdp.SessionDescription) bool {
	if offer == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(offer.Name)) {
	case "playback", "download":
		return false
	}
	return true
}

// randomCascadeSSRC picks a non-zero SSRC below 10^9 so its ten-digit y= form
// starts with 0, the GB/T 28181 marker for a live stream.
func randomCascadeSSRC() (uint32, error) {
	value, err := randomBroadcastSSRC()
	if err != nil {
		return 0, err
	}
	value %= 1_000_000_000
	if value == 0 {
		value = 1
	}
	return value, nil
}

// parseGBSSRC returns the SSRC from the GB28181 y= SDP line: a decimal string
// of up to ten digits that must fit in 32 bits and must not be zero.
func parseGBSSRC(body []byte) (uint32, bool) {
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "y=") {
			continue
		}
		value := strings.TrimSpace(line[2:])
		if value == "" || len(value) > 10 {
			return 0, false
		}
		for _, r := range value {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
		parsed, err := strconv.ParseUint(value, 10, 32)
		if err != nil || parsed == 0 {
			return 0, false
		}
		return uint32(parsed), true
	}
	return 0, false
}

func parseCascadeRegisterExpires(resp *sip.Response, fallback int) int {
	if resp == nil {
		return fallback
	}
	if header := resp.GetHeader("Expires"); header != nil {
		if granted, err := strconv.Atoi(strings.TrimSpace(header.Value())); err == nil && granted > 0 {
			return granted
		}
	}
	if contact := resp.GetHeader("Contact"); contact != nil {
		if granted, ok := contactExpiresParam(contact.Value()); ok && granted > 0 {
			return granted
		}
	}
	return fallback
}

func contactExpiresParam(value string) (int, bool) {
	if idx := strings.IndexByte(value, '>'); idx >= 0 {
		value = value[idx+1:]
	}
	for _, part := range strings.Split(value, ";") {
		part = strings.TrimSpace(part)
		if len(part) < len("expires=") || !strings.EqualFold(part[:len("expires=")], "expires=") {
			continue
		}
		parsed, err := strconv.Atoi(strings.TrimSpace(part[len("expires="):]))
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
