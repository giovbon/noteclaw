package httpapi

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"
)

// wrapMiddlewares applies CORS and gzip around the routed handler.
func (s *Server) wrapMiddlewares(next http.Handler) http.Handler {
	return s.corsMiddleware(s.gzipMiddleware(next))
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	allowed := s.cfg.Server.AllowedOrigins
	wildcard := false
	for _, o := range allowed {
		if o == "*" {
			wildcard = true
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if wildcard {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				for _, o := range allowed {
					if strings.EqualFold(o, origin) {
						w.Header().Set("Access-Control-Allow-Origin", origin)
						w.Header().Add("Vary", "Origin")
						w.Header().Set("Access-Control-Allow-Credentials", "true")
						break
					}
				}
			}
			w.Header().Set("Access-Control-Allow-Methods", "*")
			w.Header().Set("Access-Control-Allow-Headers", "*")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	buf       bytes.Buffer
	status    int
	gz        *gzip.Writer
	decided   bool
	committed bool
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.committed {
		return
	}
	g.status = status
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.decided {
		if g.buf.Len()+len(b) < 1000 {
			g.buf.Write(b)
			return len(b), nil
		}
		g.decide()
	}
	if g.gz != nil {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipResponseWriter) decide() {
	g.decided = true
	header := g.ResponseWriter.Header()
	status := g.status
	if status == 0 {
		status = http.StatusOK
	}
	if status == http.StatusNoContent || status == http.StatusNotModified || status < 200 ||
		header.Get("Content-Encoding") != "" || !compressible(header.Get("Content-Type")) {
		g.ResponseWriter.WriteHeader(status)
		g.committed = true
		if status != http.StatusNoContent && status != http.StatusNotModified && g.buf.Len() > 0 {
			_, _ = g.ResponseWriter.Write(g.buf.Bytes())
			g.buf.Reset()
		}
		return
	}
	if length := header.Get("Content-Length"); length != "" {
		if n, err := strconv.Atoi(length); err == nil && n < 1000 {
			g.ResponseWriter.WriteHeader(status)
			g.committed = true
			if g.buf.Len() > 0 {
				_, _ = g.ResponseWriter.Write(g.buf.Bytes())
				g.buf.Reset()
			}
			return
		}
	}
	header.Del("Content-Length")
	header.Set("Content-Encoding", "gzip")
	header.Add("Vary", "Accept-Encoding")
	g.ResponseWriter.WriteHeader(status)
	g.committed = true
	g.gz = gzip.NewWriter(g.ResponseWriter)
	if g.buf.Len() > 0 {
		_, _ = g.gz.Write(g.buf.Bytes())
		g.buf.Reset()
	}
}

func (g *gzipResponseWriter) Close() error {
	if !g.decided {
		g.decide()
	}
	if g.gz != nil {
		return g.gz.Close()
	}
	return nil
}

// Flush is provided so streaming responses are not held in the buffer forever.
func (g *gzipResponseWriter) Flush() {
	if !g.decided {
		g.decide()
	}
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func compressible(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if ct == "" {
		return true // let the sniffed type decide at write time
	}
	switch {
	case strings.HasPrefix(ct, "text/"):
		return true
	case ct == "application/json", ct == "application/javascript",
		ct == "application/xml", ct == "application/manifest+json",
		ct == "image/svg+xml", ct == "application/xhtml+xml":
		return true
	}
	return false
}

func (s *Server) gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.Close()
		next.ServeHTTP(gw, r)
	})
}
