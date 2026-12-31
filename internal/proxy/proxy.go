// Package proxy implements hurdbox's host-side credential and egress proxy.
package proxy

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const redacted = "[REDACTED]"

var stripRequestHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "x-api-key": true,
	"x-goog-api-key": true, "api-key": true,
}

var hopByHop = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true,
	"proxy-authorization": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true, "proxy-connection": true,
	"content-length": true,
}

type Options struct {
	Allowed        func(host string) bool
	SecretFor      func(host string) (string, bool)
	UpstreamScheme string
	Logger         *log.Logger
}

type Server struct {
	options Options
	client  *http.Client
}

func New(options Options) *Server {
	if options.UpstreamScheme == "" {
		options.UpstreamScheme = "https"
	}
	if options.Allowed == nil {
		options.Allowed = func(string) bool { return false }
	}
	if options.SecretFor == nil {
		options.SecretFor = func(string) (string, bool) { return "", false }
	}
	if options.Logger == nil {
		options.Logger = log.New(io.Discard, "", 0)
	}
	return &Server{options: options, client: &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: 30 * time.Second,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		s.handleConnect(w, r)
		return
	}
	s.handleProxied(w, r)
}

func (s *Server) handleProxied(w http.ResponseWriter, r *http.Request) {
	scheme, host, port, rest, err := s.route(r)
	if err != nil {
		s.badRoute(w, r)
		return
	}
	if !s.options.Allowed(host) {
		s.deny(w, r, host, rest)
		return
	}
	secret, hasSecret := s.options.SecretFor(host)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.upstreamError(w, r, host, rest, err)
		return
	}
	target := &url.URL{Scheme: scheme, Host: authority(host, port, scheme), Path: "/", RawPath: ""}
	// rest already contains an escaped path and optional query; parse it as a relative reference.
	rel, err := url.Parse(rest)
	if err != nil {
		s.upstreamError(w, r, host, rest, err)
		return
	}
	target = target.ResolveReference(rel)
	outbound, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		s.upstreamError(w, r, host, rest, err)
		return
	}
	copyHeaders(outbound.Header, r.Header)
	if hasSecret {
		outbound.Header.Set("Authorization", "Bearer "+secret)
	}
	response, err := s.client.Do(outbound)
	if err != nil {
		s.upstreamError(w, r, host, rest, err)
		return
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		s.upstreamError(w, r, host, rest, err)
		return
	}
	if hasSecret {
		responseBody = scrub(responseBody, response.Header.Get("Content-Type"), secret)
	}
	copyHeaders(w.Header(), response.Header)
	w.Header().Set("Content-Length", strconv.Itoa(len(responseBody)))
	w.Header().Set("Connection", "close")
	w.WriteHeader(response.StatusCode)
	if r.Method != http.MethodHead {
		_, _ = w.Write(responseBody)
	}
	s.audit("ALLOW", r.Method, host+" "+rest, response.StatusCode, len(responseBody), hasSecret)
}

func (s *Server) route(r *http.Request) (scheme, host string, port int, rest string, err error) {
	if r.URL.IsAbs() && (r.URL.Scheme == "http" || r.URL.Scheme == "https") {
		scheme = r.URL.Scheme
		host = r.URL.Hostname()
		port = 80
		if scheme == "https" {
			port = 443
		}
		if value := r.URL.Port(); value != "" {
			port, err = strconv.Atoi(value)
			if err != nil {
				return "", "", 0, "", err
			}
		}
		return scheme, host, port, r.URL.RequestURI(), nil
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.RequestURI(), "/"), "/", 2)
	if len(parts) != 2 || !strings.Contains(parts[0], ".") {
		return "", "", 0, "", fmt.Errorf("invalid origin-form route")
	}
	scheme = s.options.UpstreamScheme
	port = 443
	if scheme == "http" {
		port = 80
	}
	host, port, err = splitNetloc(parts[0], port)
	return scheme, host, port, "/" + parts[1], err
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Host
	if target == "" {
		target = r.Host
	}
	host, port, err := splitNetloc(target, 443)
	if err != nil || !s.options.Allowed(host) {
		s.deny(w, r, host, "")
		return
	}
	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 30*time.Second)
	if err != nil {
		s.upstreamError(w, r, host+":"+strconv.Itoa(port), "", err)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "tunneling unsupported", http.StatusInternalServerError)
		return
	}
	client, rw, err := hijacker.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		client.Close()
		upstream.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		client.Close()
		upstream.Close()
		return
	}
	s.audit("ALLOW", r.Method, target, http.StatusOK, 0, false)
	var wg sync.WaitGroup
	wg.Add(2)
	go pump(&wg, client, upstream)
	go pump(&wg, upstream, client)
	wg.Wait()
}

func pump(wg *sync.WaitGroup, dst net.Conn, src net.Conn) {
	defer wg.Done()
	_, _ = io.Copy(dst, src)
	if tcp, ok := dst.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	} else {
		_ = dst.Close()
	}
	if tcp, ok := src.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
}

func (s *Server) deny(w http.ResponseWriter, r *http.Request, host, rest string) {
	body := "hurdbox credproxy: host not allowed by policy\n"
	s.writePlain(w, r, http.StatusForbidden, body)
	s.audit("DENY", r.Method, host+" "+rest, http.StatusForbidden, len(body), false)
}

func (s *Server) badRoute(w http.ResponseWriter, r *http.Request) {
	body := "hurdbox credproxy: origin-form requests must be /HOST[:PORT]/rest (e.g. /api.anthropic.com/v1/messages)\n"
	s.writePlain(w, r, http.StatusNotFound, body)
	s.audit("BAD-ROUTE", r.Method, r.Host+" "+r.URL.RequestURI(), http.StatusNotFound, len(body), false)
}

func (s *Server) upstreamError(w http.ResponseWriter, r *http.Request, host, rest string, err error) {
	body := "hurdbox credproxy: upstream failed: " + err.Error() + "\n"
	s.writePlain(w, r, http.StatusBadGateway, body)
	s.audit("ALLOW", r.Method, host+" "+rest, http.StatusBadGateway, len(body), false)
}

func (s *Server) writePlain(w http.ResponseWriter, r *http.Request, status int, body string) {
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, body)
	}
}

func (s *Server) audit(verdict, method, target string, status, bytes int, credential bool) {
	cred := "no"
	if credential {
		cred = "yes"
	}
	s.options.Logger.Printf("%s %s %s %s -> %d %db cred=%s",
		time.Now().Format("2006-01-02T15:04:05"), verdict, method, target, status, bytes, cred)
}

func copyHeaders(dst, src http.Header) {
	for name, values := range src {
		lower := strings.ToLower(name)
		if hopByHop[lower] || stripRequestHeaders[lower] {
			continue
		}
		for _, value := range values {
			dst.Add(name, value)
		}
	}
}

func scrub(body []byte, contentType, secret string) []byte {
	scrubType := strings.HasPrefix(contentType, "text/") ||
		strings.HasPrefix(contentType, "application/json") ||
		strings.HasPrefix(contentType, "application/xml") ||
		strings.HasPrefix(contentType, "application/javascript") ||
		strings.HasPrefix(contentType, "application/x-www-form-urlencoded")
	if !scrubType || secret == "" {
		return body
	}
	for _, variant := range []string{secret, strings.ReplaceAll(secret, `\`, `\\`)} {
		body = bytes.ReplaceAll(body, []byte(variant), []byte(redacted))
	}
	return body
}

func splitNetloc(netloc string, defaultPort int) (string, int, error) {
	if !strings.Contains(netloc, ":") {
		return netloc, defaultPort, nil
	}
	host, portText, err := net.SplitHostPort(netloc)
	if err != nil {
		// Preserve the legacy host:port form without requiring brackets.
		index := strings.LastIndex(netloc, ":")
		host, portText = netloc[:index], netloc[index+1:]
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return host, 0, fmt.Errorf("invalid port in %q", netloc)
	}
	return host, port, nil
}

func authority(host string, port int, scheme string) string {
	if (scheme == "http" && port == 80) || (scheme == "https" && port == 443) {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}
