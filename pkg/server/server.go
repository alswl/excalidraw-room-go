// Package server owns HTTP and Socket.IO transport wiring.
package server

import (
	"net/http"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/go-chi/chi/v5"
	socketio "github.com/zishang520/socket.io/v2/socket"
)

// Server combines the HTTP handler and Socket.IO lifecycle that must be
// closed before the underlying HTTP server shuts down.
type Server struct {
	Handler http.Handler
	io      *socketio.Server
}

// New explicitly wires the application's transport dependencies.
func New(cfg config.Config) *Server {
	router := chi.NewRouter()
	router.Use(requestID, requestLogger, recovery)

	var coordinator *agentroom.Coordinator
	if cfg.AgentRoomCreateToken != "" {
		coordinator = agentroom.NewCoordinator(cfg.AgentRoomCreateToken)
		router.Post(agentroom.Path, coordinator.Create)
		router.Get(agentroom.Path+"/{room}", coordinator.Room)
		router.Put(agentroom.Path+"/{room}", coordinator.Room)
		router.Get(agentroom.Path+"/{room}/requests/{request}", coordinator.Room)
		actor := agentroom.Path + "/{room}/actors/{actor}"
		router.Put(actor, coordinator.ActorRequest)
		router.Post(actor+"/rejections", coordinator.ActorRejection)
		router.Get(actor+"/requests/{request}", coordinator.ActorRequest)
		router.Get(agentroom.Path+"/{room}/members", coordinator.Presence)
		router.Post(agentroom.Path+"/{room}/members/{member}", coordinator.Presence)
		router.Delete(agentroom.Path+"/{room}/members/{member}", coordinator.Presence)
		router.Get(agentroom.Path+"/{room}/members/{member}/events", coordinator.Presence)
		browser := agentroom.Path + "/{room}/browser/{target}"
		router.Post(browser, coordinator.ManageBrowser)
		router.Delete(browser, coordinator.ManageBrowser)
		router.Get(browser+"/head", coordinator.BrowserHead)
		router.Get(browser+"/applications/{request}", coordinator.BrowserApplication)
		router.Put(browser+"/applications/{request}", coordinator.BrowserApplication)
		router.Get(browser+"/writes/head", coordinator.BrowserWriteHead)
		router.Put(browser+"/writes", coordinator.BrowserWrite)
		router.Get(browser+"/writes/requests/{request}", coordinator.BrowserWriteStatus)
		router.Get(browser+"/observations/head", coordinator.BrowserObservationHead)
		router.Get(browser+"/observations/{writer}/requests/{request}", coordinator.BrowserObservation)
		router.Put(browser+"/observations/{writer}/requests/{request}", coordinator.BrowserObservation)
		router.Get(browser+"/actor-applications/head", coordinator.ActorBrowserHead)
		router.Get(browser+"/actor-applications/{actor}/requests/{request}", coordinator.ActorBrowserApplication)
		router.Put(browser+"/actor-applications/{actor}/requests/{request}", coordinator.ActorBrowserApplication)
	}
	setupHTTP(router, cfg.StaticDir)

	// Guard against a zero-value Config (e.g. tests constructing it directly)
	// so the server always runs with a usable buffer size.
	maxBuf := cfg.MaxHTTPBufferSize
	if maxBuf <= 0 {
		maxBuf = config.DefaultMaxHTTPBufferSize
	}
	io := setupSocketIO(cfg.CORSOrigin, maxBuf, coordinator)
	sioHandler := io.ServeHandler(nil)
	router.Handle("/socket.io/*", sioHandler)
	router.Handle("/socket.io", sioHandler)

	return &Server{Handler: router, io: io}
}

// Close terminates Socket.IO clients, allowing long-polling requests to drain
// during HTTP server shutdown.
func (s *Server) Close() error {
	var closeErr error
	s.io.Close(func(err error) { closeErr = err })
	return closeErr
}
