package sip

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/config"
)

// sipClient wraps sipgo Client for sending requests.
type sipClient struct {
	client *sipgo.Client
}

func (c *sipClient) writeRequest(ctx context.Context, req *sip.Request) error {
	_, err := c.client.TransactionRequest(ctx, req)
	return err
}

type writeDeadlineSetter interface {
	SetWriteDeadline(time.Time) error
}

func (c *sipClient) writeACK(ctx context.Context, req *sip.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := sipgo.ClientRequestBuild(c.client, req); err != nil {
		return fmt.Errorf("build ACK request: %w", err)
	}
	if c.client.TxRequester != nil {
		_, err := c.client.TxRequester.Request(ctx, req)
		return err
	}

	conn, err := c.client.TransportLayer().ClientRequestConnection(ctx, req)
	if err != nil {
		return fmt.Errorf("prepare ACK connection: %w", err)
	}
	defer conn.TryClose()
	return writeMessageWithContext(ctx, conn, req)
}

func writeMessageWithContext(ctx context.Context, conn sip.Connection, msg sip.Message) error {
	setDeadline, ok := connectionWriteDeadline(conn)
	if !ok {
		return fmt.Errorf("SIP connection %T does not support bounded writes", conn)
	}
	deadline, hasDeadline := ctx.Deadline()
	if hasDeadline {
		if err := setDeadline(deadline); err != nil {
			return fmt.Errorf("set SIP write deadline: %w", err)
		}
	}

	writeDone := make(chan struct{})
	watcherDone := make(chan struct{})
	var interruptErr error
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			if err := setDeadline(time.Now()); err != nil {
				interruptErr = errors.Join(err, conn.Close())
			}
		case <-writeDone:
		}
	}()

	writeErr := conn.WriteMsg(msg)
	close(writeDone)
	<-watcherDone
	clearErr := setDeadline(time.Time{})
	ctxErr := ctx.Err()
	if ctxErr == nil && hasDeadline && !time.Now().Before(deadline) {
		ctxErr = context.DeadlineExceeded
	}
	if ctxErr != nil {
		return errors.Join(ctxErr, interruptErr, writeErr, clearErr)
	}
	return errors.Join(interruptErr, writeErr, clearErr)
}

func connectionWriteDeadline(conn sip.Connection) (func(time.Time) error, bool) {
	if setter, ok := conn.(writeDeadlineSetter); ok {
		return setter.SetWriteDeadline, true
	}
	if udpConn, ok := conn.(*sip.UDPConnection); ok && udpConn.PacketConn != nil {
		return udpConn.PacketConn.SetWriteDeadline, true
	}
	return nil, false
}

// service is the concrete implementation of SIPService.
type service struct {
	mu sync.RWMutex

	registerHandlers  []RegisterHandler
	inviteHandlers    []InviteHandler
	byeHandlers       []ByeHandler
	messageHandlers   []MessageHandler
	infoHandlers      []InfoHandler
	subscribeHandlers []SubscribeHandler
	notifyHandlers    []NotifyHandler

	ua        *sipgo.UserAgent
	server    *sipgo.Server
	client    *sipClient
	localAddr string
	serverID  string
	domain    string

	cancelFunc    context.CancelFunc
	listenerStart sync.WaitGroup
	listenerDone  sync.WaitGroup
}

func newService() *service {
	return &service{}
}

func (s *service) init(cfg config.SIPConfig) error {
	ua, err := sipgo.NewUA(
		sipgo.WithUserAgent("LiveForge"),
		sipgo.WithUserAgentHostname(cfg.Domain),
	)
	if err != nil {
		return fmt.Errorf("sip: create UA: %w", err)
	}
	s.ua = ua

	srv, err := sipgo.NewServer(ua)
	if err != nil {
		return fmt.Errorf("sip: create server: %w", err)
	}
	s.server = srv

	client, err := sipgo.NewClient(ua)
	if err != nil {
		return fmt.Errorf("sip: create client: %w", err)
	}
	s.client = &sipClient{client: client}

	s.serverID = cfg.ServerID
	s.domain = cfg.Domain
	s.localAddr = cfg.Listen

	// Register SIP method handlers
	srv.OnRegister(func(req *sip.Request, tx sip.ServerTransaction) {
		s.dispatchRegister(req, tx)
	})
	srv.OnInvite(func(req *sip.Request, tx sip.ServerTransaction) {
		s.dispatchInvite(req, tx)
	})
	// A 2xx INVITE ACK is a dialog message, not a server transaction that
	// needs a response. Consume it at the transport boundary by default.
	srv.OnAck(func(req *sip.Request, tx sip.ServerTransaction) {})
	srv.OnBye(func(req *sip.Request, tx sip.ServerTransaction) {
		s.dispatchBye(req, tx)
	})
	srv.OnMessage(func(req *sip.Request, tx sip.ServerTransaction) {
		s.dispatchMessage(req, tx)
	})
	srv.OnInfo(func(req *sip.Request, tx sip.ServerTransaction) {
		s.dispatchInfo(req, tx)
	})
	srv.OnSubscribe(func(req *sip.Request, tx sip.ServerTransaction) {
		s.dispatchSubscribe(req, tx)
	})
	srv.OnNotify(func(req *sip.Request, tx sip.ServerTransaction) {
		s.dispatchNotify(req, tx)
	})

	// Start listeners
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelFunc = cancel

	for _, transport := range cfg.Transport {
		transport := transport
		s.listenerStart.Add(1)
		s.listenerDone.Add(1)
		var started sync.Once
		markStarted := func() {
			started.Do(s.listenerStart.Done)
		}
		listenerCtx := context.WithValue(ctx, sipgo.ListenReadyCtxKey, sipgo.ListenReadyFuncCtxValue(func(string, string) {
			markStarted()
		}))
		go func() {
			defer s.listenerDone.Done()
			defer markStarted()
			s.serveListener(listenerCtx, srv, transport, cfg.Listen)
		}()
		slog.Info("listening", "module", "sip", "transport", transport, "addr", cfg.Listen)
	}

	return nil
}

func (s *service) serveListener(ctx context.Context, srv *sipgo.Server, transport, addr string) {
	err := srv.ListenAndServe(ctx, transport, addr)
	if err == nil || (ctx.Err() != nil && errors.Is(err, net.ErrClosed)) {
		return
	}
	slog.Error("sip listener stopped", "module", "sip", "transport", transport, "error", err)
}

func (s *service) close() {
	s.listenerStart.Wait()
	if s.cancelFunc != nil {
		s.cancelFunc()
	}
	s.listenerDone.Wait()
}

// --- SIPService interface ---

func (s *service) OnRegister(handler RegisterHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registerHandlers = append(s.registerHandlers, handler)
}

func (s *service) OnInvite(handler InviteHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inviteHandlers = append(s.inviteHandlers, handler)
}

func (s *service) OnBye(handler ByeHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byeHandlers = append(s.byeHandlers, handler)
}

func (s *service) OnMessage(handler MessageHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messageHandlers = append(s.messageHandlers, handler)
}

func (s *service) OnInfo(handler InfoHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.infoHandlers = append(s.infoHandlers, handler)
}

func (s *service) OnSubscribe(handler SubscribeHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subscribeHandlers = append(s.subscribeHandlers, handler)
}

func (s *service) OnNotify(handler NotifyHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notifyHandlers = append(s.notifyHandlers, handler)
}

func (s *service) SendRequest(ctx context.Context, req *sip.Request) (*sip.Response, error) {
	if s.client == nil {
		return nil, fmt.Errorf("sip: client not initialized")
	}
	tx, err := s.client.client.TransactionRequest(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("sip: send request: %w", err)
	}
	defer tx.Terminate()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resp := <-tx.Responses():
		return resp, nil
	}
}

func (s *service) SendInvite(ctx context.Context, req *sip.Request) (*InviteTransaction, error) {
	if s.client == nil {
		return nil, fmt.Errorf("sip: client not initialized")
	}
	tx, err := s.client.client.TransactionRequest(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("sip: send INVITE: %w", err)
	}

	invTx := &InviteTransaction{
		clientTx:       tx,
		client:         s.client,
		request:        req,
		done:           make(chan struct{}),
		closeRequested: make(chan struct{}),
	}

	// Wait for final response in background
	go func() {
		defer invTx.finish()
		responses := tx.Responses()
		storeFinal := func(resp *sip.Response) bool {
			if resp == nil || resp.StatusCode < 200 {
				return false
			}
			invTx.mu.Lock()
			invTx.response = resp
			invTx.mu.Unlock()
			return true
		}
		storeReadyFinal := func() {
			select {
			case resp, ok := <-responses:
				if ok {
					storeFinal(resp)
				}
			default:
			}
		}
		for {
			select {
			case <-ctx.Done():
				storeReadyFinal()
				return
			case <-invTx.closeRequested:
				storeReadyFinal()
				return
			case <-tx.Done():
				storeReadyFinal()
				return
			case resp, ok := <-responses:
				if !ok {
					return
				}
				if storeFinal(resp) {
					return
				}
			}
		}
	}()

	return invTx, nil
}

func (s *service) LocalAddr() string { return s.localAddr }
func (s *service) ServerID() string  { return s.serverID }
func (s *service) Domain() string    { return s.domain }

// claimableServerTransaction wraps a server transaction so a handler can claim
// the request and stop dispatch to later handlers. Handlers opt in by
// type-asserting the transaction to interface{ Claim() }.
type claimableServerTransaction struct {
	sip.ServerTransaction
	claimed atomic.Bool
}

// Claim marks the request as handled by the claiming handler.
func (t *claimableServerTransaction) Claim() { t.claimed.Store(true) }

func (t *claimableServerTransaction) isClaimed() bool { return t.claimed.Load() }

// runClaimable invokes handlers in registration order until one claims the
// transaction. Handlers that do not call Claim keep the original fan-out
// behavior.
func runClaimable[T any](handlers []T, tx sip.ServerTransaction, invoke func(T, sip.ServerTransaction)) {
	if len(handlers) == 1 {
		invoke(handlers[0], tx)
		return
	}
	claimTx := &claimableServerTransaction{ServerTransaction: tx}
	for _, h := range handlers {
		invoke(h, claimTx)
		if claimTx.isClaimed() {
			return
		}
	}
}

// --- dispatch methods ---

func (s *service) dispatchRegister(req *sip.Request, tx sip.ServerTransaction) {
	s.mu.RLock()
	handlers := make([]RegisterHandler, len(s.registerHandlers))
	copy(handlers, s.registerHandlers)
	s.mu.RUnlock()

	if len(handlers) == 0 {
		resp := sip.NewResponseFromRequest(req, 405, "Method Not Allowed", nil)
		tx.Respond(resp)
		return
	}
	runClaimable(handlers, tx, func(h RegisterHandler, tx sip.ServerTransaction) { h(req, tx) })
}

func (s *service) dispatchInvite(req *sip.Request, tx sip.ServerTransaction) {
	s.mu.RLock()
	handlers := make([]InviteHandler, len(s.inviteHandlers))
	copy(handlers, s.inviteHandlers)
	s.mu.RUnlock()

	if len(handlers) == 0 {
		resp := sip.NewResponseFromRequest(req, 405, "Method Not Allowed", nil)
		tx.Respond(resp)
		return
	}
	runClaimable(handlers, tx, func(h InviteHandler, tx sip.ServerTransaction) { h(req, tx) })
}

func (s *service) dispatchBye(req *sip.Request, tx sip.ServerTransaction) {
	s.mu.RLock()
	handlers := make([]ByeHandler, len(s.byeHandlers))
	copy(handlers, s.byeHandlers)
	s.mu.RUnlock()

	if len(handlers) == 0 {
		resp := sip.NewResponseFromRequest(req, 200, "OK", nil)
		tx.Respond(resp)
		return
	}
	runClaimable(handlers, tx, func(h ByeHandler, tx sip.ServerTransaction) { h(req, tx) })
}

func (s *service) dispatchInfo(req *sip.Request, tx sip.ServerTransaction) {
	s.mu.RLock()
	handlers := make([]InfoHandler, len(s.infoHandlers))
	copy(handlers, s.infoHandlers)
	s.mu.RUnlock()

	if len(handlers) == 0 {
		resp := sip.NewResponseFromRequest(req, 405, "Method Not Allowed", nil)
		_ = tx.Respond(resp)
		return
	}
	runClaimable(handlers, tx, func(h InfoHandler, tx sip.ServerTransaction) { h(req, tx) })
}

func (s *service) dispatchMessage(req *sip.Request, tx sip.ServerTransaction) {
	s.mu.RLock()
	handlers := make([]MessageHandler, len(s.messageHandlers))
	copy(handlers, s.messageHandlers)
	s.mu.RUnlock()

	if len(handlers) == 0 {
		resp := sip.NewResponseFromRequest(req, 200, "OK", nil)
		tx.Respond(resp)
		return
	}
	runClaimable(handlers, tx, func(h MessageHandler, tx sip.ServerTransaction) { h(req, tx) })
}

func (s *service) dispatchSubscribe(req *sip.Request, tx sip.ServerTransaction) {
	s.mu.RLock()
	handlers := make([]SubscribeHandler, len(s.subscribeHandlers))
	copy(handlers, s.subscribeHandlers)
	s.mu.RUnlock()

	if len(handlers) == 0 {
		resp := sip.NewResponseFromRequest(req, 405, "Method Not Allowed", nil)
		tx.Respond(resp)
		return
	}
	runClaimable(handlers, tx, func(h SubscribeHandler, tx sip.ServerTransaction) { h(req, tx) })
}

func (s *service) dispatchNotify(req *sip.Request, tx sip.ServerTransaction) {
	s.mu.RLock()
	handlers := make([]NotifyHandler, len(s.notifyHandlers))
	copy(handlers, s.notifyHandlers)
	s.mu.RUnlock()

	if len(handlers) == 0 {
		resp := sip.NewResponseFromRequest(req, 200, "OK", nil)
		tx.Respond(resp)
		return
	}
	runClaimable(handlers, tx, func(h NotifyHandler, tx sip.ServerTransaction) { h(req, tx) })
}
