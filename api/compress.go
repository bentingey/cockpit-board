package main

import (
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// compressible are the answers worth gzipping: the board's JSON and the page's script and style.
// Fonts and images are compressed already.
var compressible = map[string]bool{
	"application/json":       true,
	"text/javascript":        true,
	"application/javascript": true,
	"text/css":               true,
}

const immutableAsset = "public, max-age=31536000, immutable"

var gzPool = sync.Pool{New: func() any { return gzip.NewWriter(nil) }}

// acceptsGzip reports whether an Accept-Encoding header lists gzip with a non-zero weight.
func acceptsGzip(h string) bool {
	for _, part := range strings.Split(h, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		if _, q, ok := strings.Cut(strings.ReplaceAll(params, " ", ""), "q="); ok {
			if f, err := strconv.ParseFloat(q, 64); err == nil && f == 0 {
				return false
			}
		}
		return true
	}
	return false
}

// compressed answers h's reads with gzip when the client accepts it and the answer is JSON, script
// or style, and marks the built assets (hashed names, so never stale) immutable for a year. Only the
// 200 answer changes: a 304, an error or a range read goes out as it was.
func compressed(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.ServeHTTP(w, r)
			return
		}
		cw := &compressWriter{ResponseWriter: w,
			gzip:  acceptsGzip(r.Header.Get("Accept-Encoding")) && r.Header.Get("Range") == "",
			asset: strings.HasPrefix(r.URL.Path, "/assets/") && !strings.HasSuffix(r.URL.Path, "/")}
		defer cw.close()
		h.ServeHTTP(cw, r)
	})
}

type compressWriter struct {
	http.ResponseWriter
	gzip, asset bool // the client accepts gzip; the path is a built asset
	started     bool
	zw          *gzip.Writer
}

func (c *compressWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (c *compressWriter) WriteHeader(code int) {
	if c.started {
		return
	}
	c.started = true
	h := c.Header()
	if code == http.StatusOK {
		if c.asset {
			h.Set("Cache-Control", immutableAsset)
		}
		ct, _, _ := strings.Cut(h.Get("Content-Type"), ";")
		if compressible[strings.TrimSpace(ct)] && h.Get("Content-Encoding") == "" {
			h.Add("Vary", "Accept-Encoding")
			if c.gzip {
				h.Del("Content-Length")
				h.Del("Accept-Ranges")
				h.Set("Content-Encoding", "gzip")
				c.zw = gzPool.Get().(*gzip.Writer)
				c.zw.Reset(c.ResponseWriter)
			}
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *compressWriter) Write(p []byte) (int, error) {
	if !c.started {
		// net/http sniffs a missing Content-Type from the first bytes; do the same before deciding.
		if c.Header().Get("Content-Type") == "" {
			c.Header().Set("Content-Type", http.DetectContentType(p))
		}
		c.WriteHeader(http.StatusOK)
	}
	if c.zw != nil {
		return c.zw.Write(p)
	}
	return c.ResponseWriter.Write(p)
}

func (c *compressWriter) Flush() {
	if c.zw != nil {
		c.zw.Flush()
	}
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *compressWriter) close() {
	if c.zw == nil {
		return
	}
	c.zw.Close()
	c.zw.Reset(nil)
	gzPool.Put(c.zw)
	c.zw = nil
}
