package screencast

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

//go:embed viewer/index.html viewer/viewer.js viewer/viewer.css viewer/favicon.svg
var viewerFS embed.FS

// contentSecurityPolicy of every response. The page consists of its own
// three files; nothing inline, nothing from elsewhere. connect-src 'self'
// covers the two WebSockets, blob: the object URLs of still images.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; " +
	"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Handler serves the viewer and the stream:
//
//	GET /             the viewer page (with /viewer.js and /viewer.css)
//	GET /status       Status as JSON
//	GET /video        WebSocket, H.264 in the framing of frame.go
//	GET /video.mjpeg  multipart/x-mixed-replace of JPEG images
//	GET /still.png    one picture (also /still.jpg)
//	GET /input        WebSocket, input messages (input.go)
//
// All paths are relative in the page, so the handler works behind a proxy
// that serves it at the root of some host, which is what a preview does.
// It answers only requests addressed to localhost: a page on another site
// that resolves its own name to 127.0.0.1 gets nothing.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.asset("viewer/index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /viewer.js", s.asset("viewer/viewer.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /viewer.css", s.asset("viewer/viewer.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /favicon.svg", s.asset("viewer/favicon.svg", "image/svg+xml"))
	mux.HandleFunc("GET /status", s.serveStatus)
	mux.HandleFunc("GET /video", s.serveVideo)
	mux.HandleFunc("GET /video.mjpeg", s.serveMJPEG)
	mux.HandleFunc("GET /still.png", s.serveStill)
	mux.HandleFunc("GET /still.jpg", s.serveStill)
	mux.HandleFunc("GET /input", s.serveInput)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		if !localHost(r.Host) {
			httpError(w, http.StatusForbidden, "this stream only answers requests to localhost")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func localHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func httpError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]string{"error": msg})
	_, _ = w.Write(append(b, '\n'))
}

func (s *Server) asset(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := viewerFS.ReadFile(name)
		if err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(b)
	}
}

func (s *Server) serveStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.Status())
}

// acceptWS upgrades a request. The library refuses handshakes whose Origin
// is not the host the request was addressed to, which keeps other sites in
// the viewer's browser from connecting.
func acceptWS(w http.ResponseWriter, r *http.Request) (*websocket.Conn, bool) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return nil, false // Accept has answered
	}
	return c, true
}

const wsWriteTimeout = 15 * time.Second

func (s *Server) serveVideo(w http.ResponseWriter, r *http.Request) {
	sub, err := s.hub.subscribe(subH264)
	if err != nil {
		httpError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer s.hub.unsubscribe(sub)
	c, ok := acceptWS(w, r)
	if !ok {
		return
	}
	defer c.CloseNow()
	// The viewer sends nothing; reading notices that it left.
	ctx := c.CloseRead(r.Context())
	for {
		select {
		case msg, ok := <-sub.ch:
			if !ok {
				_ = c.Close(websocket.StatusGoingAway, truncate(sub.err.Error(), 120))
				return
			}
			wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := c.Write(wctx, websocket.MessageBinary, msg)
			cancel()
			if err != nil {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Server) serveMJPEG(w http.ResponseWriter, r *http.Request) {
	sub, err := s.hub.subscribe(subJPEG)
	if err != nil {
		httpError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer s.hub.unsubscribe(sub)
	const boundary = "galactusframe"
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	rc := http.NewResponseController(w)
	for {
		select {
		case img, ok := <-sub.ch:
			if !ok {
				return
			}
			_ = rc.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
			_, err := fmt.Fprintf(w, "--%s\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", boundary, len(img))
			if err == nil {
				_, err = w.Write(img)
			}
			if err == nil {
				_, err = w.Write([]byte("\r\n"))
			}
			if err != nil || rc.Flush() != nil {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) serveStill(w http.ResponseWriter, r *http.Request) {
	asPNG := strings.HasSuffix(r.URL.Path, ".png")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := s.still(ctx, asPNG)
	if err != nil {
		httpError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if asPNG {
		w.Header().Set("Content-Type", "image/png")
	} else {
		w.Header().Set("Content-Type", "image/jpeg")
	}
	_, _ = w.Write(out)
}

// getInjector returns the injector, creating it on first use. For the
// node's own session that is the moment a virtual pointer and keyboard
// appear in it, so it does not happen before a viewer asks and never when
// input is not allowed.
func (s *Server) getInjector() (injector, string) {
	s.imu.Lock()
	defer s.imu.Unlock()
	if s.inputReason != "" {
		return nil, s.inputReason
	}
	if s.injector != nil && s.injector.err() == nil {
		return s.injector, ""
	}
	if s.injector != nil {
		s.injector.close() // the compositor was restarted
		s.injector = nil
	}
	if s.ctx.Err() != nil {
		return nil, "the stream is closed"
	}
	in, err := s.src.input()
	if err != nil {
		return nil, err.Error()
	}
	s.injector = in
	return in, ""
}

func (s *Server) serveInput(w http.ResponseWriter, r *http.Request) {
	in, reason := s.getInjector()
	if in == nil {
		httpError(w, http.StatusForbidden, reason)
		return
	}
	c, ok := acceptWS(w, r)
	if !ok {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(64 << 10)
	// Whatever this viewer still holds down is let go when it leaves.
	defer in.releaseAll()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-s.ctx.Done():
			_ = c.Close(websocket.StatusGoingAway, "the stream is closed")
		case <-ctx.Done():
		}
	}()
	for {
		typ, msg, err := c.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			_ = c.Close(websocket.StatusUnsupportedData, "text messages only")
			return
		}
		reply, err := applyInput(in, msg)
		if err != nil {
			_ = c.Close(websocket.StatusPolicyViolation, err.Error())
			return
		}
		if reply != nil {
			wctx, wcancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := c.Write(wctx, websocket.MessageText, reply)
			wcancel()
			if err != nil {
				return
			}
		}
	}
}

// Still returns the screen as it is now, as PNG. It is what a screenshot
// of a virtual display is made of.
func (s *Server) Still(ctx context.Context) ([]byte, error) {
	return s.still(ctx, true)
}

func (s *Server) still(ctx context.Context, asPNG bool) ([]byte, error) {
	if s.src.err == nil && s.src.frames == nil {
		return s.hub.grabStill(ctx, asPNG)
	}
	sub, err := s.hub.subscribe(subStill)
	if err != nil {
		return nil, err
	}
	defer s.hub.unsubscribe(sub)
	select {
	case img := <-sub.still:
		var buf bytes.Buffer
		if asPNG {
			err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img)
		} else {
			err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
		}
		return buf.Bytes(), err
	case <-sub.ch:
		return nil, sub.err
	case <-ctx.Done():
		return nil, errors.New("no picture in time")
	}
}
