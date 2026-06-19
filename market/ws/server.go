package ws

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tent-of-trials/market/matching"
	"github.com/tent-of-trials/market/types"
	"go.uber.org/zap"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

// defaultHeartbeatInterval is the default ping interval (seconds).
const defaultHeartbeatInterval = 30

// getHeartbeatInterval reads WS_HEARTBEAT_INTERVAL_SECS from the environment,
// falling back to 30 seconds when unset or invalid.
func getHeartbeatInterval() time.Duration {
	secs := defaultHeartbeatInterval
	if v := os.Getenv("WS_HEARTBEAT_INTERVAL_SECS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			secs = parsed
		}
	}
	return time.Duration(secs) * time.Second
}

type Client struct {
	hub       *Hub
	conn      *websocket.Conn
	send      chan []byte
	subs      map[types.Symbol]struct{}
	remote    string
	mu        sync.Mutex

	// heartbeat tracking
	lastPongAt  time.Time
	heartbeatMu sync.RWMutex
}

// LastPongAt returns the timestamp of the most recent pong received.
func (c *Client) LastPongAt() time.Time {
	c.heartbeatMu.RLock()
	defer c.heartbeatMu.RUnlock()
	return c.lastPongAt
}

// updatePong records that a pong frame was received from the client.
func (c *Client) updatePong() {
	c.heartbeatMu.Lock()
	c.lastPongAt = time.Now()
	c.heartbeatMu.Unlock()
}

type Hub struct {
	clients    map[*Client]struct{}
	register   chan *Client
	unregister chan *Client
	broadcast  chan []byte
	logger     *zap.Logger
	mu         sync.RWMutex

	// activeConnCount tracks the number of currently connected clients.
	activeConnCount atomic.Int64
}

// ActiveConnections returns the current number of connected clients.
func (h *Hub) ActiveConnections() int64 {
	return h.activeConnCount.Load()
}

type Server struct {
	hub               *Hub
	engine            *matching.MatchingEngine
	logger            *zap.Logger
	port              int
	srv               *http.Server
	heartbeatInterval time.Duration
}

func NewHub(logger *zap.Logger) *Hub {
	return &Hub{
		clients:    make(map[*Client]struct{}),
		register:   make(chan *Client),
		unregister: make(chan *Client),
		broadcast:  make(chan []byte, 256),
		logger:     logger,
	}
}

func (h *Hub) Run() {
	for {
		select {
		case client := <-h.register:
			h.mu.Lock()
			h.clients[client] = struct{}{}
			h.activeConnCount.Add(1)
			h.mu.Unlock()
			h.logger.Info("client connected",
				zap.String("remote", client.remote),
				zap.Int64("total", h.ActiveConnections()),
			)

		case client := <-h.unregister:
			h.mu.Lock()
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				close(client.send)
				h.activeConnCount.Add(-1)
			}
			h.mu.Unlock()
			h.logger.Info("client disconnected",
				zap.String("remote", client.remote),
				zap.Int64("total", h.ActiveConnections()),
			)

		case message := <-h.broadcast:
			h.mu.RLock()
			for client := range h.clients {
				select {
				case client.send <- message:
				default:
					close(client.send)
					delete(h.clients, client)
					h.activeConnCount.Add(-1)
				}
			}
			h.mu.RUnlock()
		}
	}
}

func NewServer(hub *Hub, engine *matching.MatchingEngine, logger *zap.Logger, port int) *Server {
	return &Server{
		hub:               hub,
		engine:            engine,
		logger:            logger,
		port:              port,
		heartbeatInterval: getHeartbeatInterval(),
	}
}

// HeartbeatInterval returns the configured ping interval.
func (s *Server) HeartbeatInterval() time.Duration {
	return s.heartbeatInterval
}

func (s *Server) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWebSocket)
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/api/v1/trades", s.handleGetTrades)
	mux.HandleFunc("/api/v1/depth", s.handleGetDepth)

	s.srv = &http.Server{
		Addr:         fmt.Sprintf(":%d", s.port),
		Handler:      mux,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	return s.srv.ListenAndServe()
}

func (s *Server) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.srv.Shutdown(ctx)
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Error("websocket upgrade failed", zap.Error(err))
		return
	}

	client := &Client{
		hub:       s.hub,
		conn:      conn,
		send:      make(chan []byte, 256),
		subs:      make(map[types.Symbol]struct{}),
		remote:    r.RemoteAddr,
		lastPongAt: time.Now(),
	}

	s.hub.register <- client

	go client.writePump(s.heartbeatInterval, s.hub)
	go client.readPump(s.heartbeatInterval)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":             "ok",
		"service":            "tent-market",
		"time":               time.Now().Unix(),
		"active_connections": s.hub.ActiveConnections(),
	})
}

func (s *Server) handleGetTrades(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	trades := s.engine.GetRecentTrades(100)
	json.NewEncoder(w).Encode(trades)
}

func (s *Server) handleGetDepth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"message": "depth endpoint"})
}

func (c *Client) readPump(heartbeatInterval time.Duration) {
	defer func() {
		c.hub.unregister <- c
		c.conn.Close()
	}()

	c.conn.SetReadLimit(65536)
	// Read deadline is two heartbeat intervals — if no pong in that window, the connection is stale.
	readDeadline := heartbeatInterval * 2
	c.conn.SetReadDeadline(time.Now().Add(readDeadline))
	c.conn.SetPongHandler(func(string) error {
		c.updatePong()
		c.conn.SetReadDeadline(time.Now().Add(readDeadline))
		return nil
	})

	for {
		_, message, err := c.conn.ReadMessage()
		if err != nil {
			break
		}

		var event map[string]interface{}
		if err := json.Unmarshal(message, &event); err != nil {
			continue
		}

		c.mu.Lock()
		c.mu.Unlock()
	}
}

func (c *Client) writePump(heartbeatInterval time.Duration, hub *Hub) {
	ticker := time.NewTicker(heartbeatInterval)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()

	idleTimeout := heartbeatInterval * 2

	for {
		select {
		case message, ok := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if !ok {
				c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, message); err != nil {
				return
			}

		case <-ticker.C:
			// Check for stale connection: if last pong is older than two intervals, close.
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
			// If no pong received within two heartbeat intervals, disconnect the client.
			sincePong := time.Since(c.LastPongAt())
			if sincePong > idleTimeout {
				c.hub.logger.Info("closing idle connection",
					zap.String("remote", c.remote),
					zap.Duration("since_pong", sincePong),
				)
				c.conn.WriteMessage(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "idle timeout"))
				return
			}
		}
	}
}
