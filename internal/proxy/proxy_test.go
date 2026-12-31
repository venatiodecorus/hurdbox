package proxy

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const testSecret = "sk-test-secret"

func newFixture(t *testing.T, contentType string) (*httptest.Server, *httptest.Server, *strings.Builder) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		fmt.Fprintf(w, `{"path":%q,"Authorization":%q,"secret":%q}`, r.URL.RequestURI(), r.Header.Get("Authorization"), testSecret)
	}))
	var logs strings.Builder
	proxyServer := httptest.NewServer(New(Options{
		Allowed: func(host string) bool { return host == "127.0.0.1" },
		SecretFor: func(host string) (string, bool) {
			if host == "127.0.0.1" {
				return testSecret, true
			}
			return "", false
		},
		UpstreamScheme: "http",
		Logger:         log.New(&logs, "", 0),
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(proxyServer.Close)
	return upstream, proxyServer, &logs
}

func TestOriginFormInjectsAndScrubsCredential(t *testing.T) {
	upstream, proxyServer, logs := newFixture(t, "application/json")
	authority := strings.TrimPrefix(upstream.URL, "http://")
	req, _ := http.NewRequest(http.MethodGet, proxyServer.URL+"/"+authority+"/echo?q=1", nil)
	req.Header.Set("Authorization", "Bearer client-dummy")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	text := string(body)
	if !strings.Contains(text, `"Authorization":"Bearer [REDACTED]"`) {
		t.Fatalf("credential not injected/scrubbed: %s", text)
	}
	if strings.Contains(text, testSecret) || strings.Contains(text, "client-dummy") {
		t.Fatalf("credential leaked: %s", text)
	}
	if !strings.Contains(text, `"/echo?q=1"`) {
		t.Fatalf("query/path not preserved: %s", text)
	}
	if !strings.Contains(logs.String(), "ALLOW GET 127.0.0.1 /echo?q=1 -> 200") || !strings.Contains(logs.String(), "cred=yes") {
		t.Fatalf("audit log = %s", logs.String())
	}
}

func TestAbsoluteFormAndDeniedHost(t *testing.T) {
	upstream, proxyServer, logs := newFixture(t, "application/json")
	proxyURL, _ := url.Parse(proxyServer.URL)
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	client := &http.Client{Transport: transport}
	request, _ := http.NewRequest(http.MethodGet, upstream.URL+"/absolute", nil)
	request.Header.Set("X-Api-Key", "client-secret")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if !strings.Contains(string(body), "[REDACTED]") || strings.Contains(string(body), testSecret) {
		t.Fatalf("absolute form body = %s", body)
	}
	response, err = client.Get("http://notallowed.test/echo")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "not allowed") {
		t.Fatalf("denied response = %d %s", response.StatusCode, body)
	}
	if !strings.Contains(logs.String(), "DENY GET notallowed.test /echo -> 403") {
		t.Fatalf("denial audit = %s", logs.String())
	}
}

func TestBadRoute(t *testing.T) {
	_, proxyServer, _ := newFixture(t, "application/json")
	response, err := http.Get(proxyServer.URL + "/not-a-route")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

func TestConnectTunnel(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	go func() {
		conn, err := upstream.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
	_, proxyServer, _ := newFixture(t, "application/json")
	proxyAddr := strings.TrimPrefix(proxyServer.URL, "http://")
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", upstream.Addr(), upstream.Addr())
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "200") {
		t.Fatalf("CONNECT status = %q", status)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	if _, err := conn.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	line, err := reader.ReadString('\n')
	if err != nil || line != "ping\n" {
		t.Fatalf("tunnel echo = %q, %v", line, err)
	}
}

func TestScrubOnlyTextTypes(t *testing.T) {
	body := []byte("prefix " + testSecret + " suffix")
	if got := string(scrub(body, "application/octet-stream", testSecret)); got != string(body) {
		t.Fatalf("binary body was scrubbed: %q", got)
	}
	if got := string(scrub(body, "text/plain", testSecret)); strings.Contains(got, testSecret) {
		t.Fatalf("text secret was not scrubbed: %q", got)
	}
}
