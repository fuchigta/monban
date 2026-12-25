package litellm

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// 接続先が決めた文字列がエラー文に出ていないことを確かめるための目印。
const marker = "INJECTED"

func fetch(baseURL string, hc *http.Client) (KeyInfo, error) {
	return (&Client{BaseURL: baseURL, APIKey: "sk-test", HTTP: hc}).FetchKeyInfo(context.Background())
}

// redirectTo は to に転送するサーバーを立てる。
func redirectTo(t *testing.T, to string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.RedirectHandler(to, http.StatusTemporaryRedirect))
	t.Cleanup(srv.Close)
	return srv
}

// 同じホスト名でもポートが違えば、転送先にはリクエスト自体を送らない（キーも届かない）。
func TestFetchKeyInfoCrossPortRedirect(t *testing.T) {
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		fmt.Fprint(w, `{"spend": 1}`)
	}))
	defer target.Close()
	srv := redirectTo(t, target.URL+"/"+marker)

	_, err := fetch(srv.URL, nil)
	if !errors.Is(err, ErrCrossOrigin) {
		t.Errorf("err = %v, want ErrCrossOrigin", err)
	}
	if err != nil && strings.Contains(err.Error(), marker) {
		t.Errorf("error leaks the redirect target: %v", err)
	}
	if hits != 0 {
		t.Errorf("redirect target received %d requests", hits)
	}
}

// 同じオリジンの中のリダイレクトには従い、キーも送る。渡されたクライアントは書き換えない。
func TestFetchKeyInfoSameOriginRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key/info" {
			http.Redirect(w, r, "/v2/key/info", http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"spend": 1.5}`)
	}))
	defer srv.Close()
	hc := srv.Client()
	ki, err := fetch(srv.URL, hc)
	if err != nil || ki.Spend != 1.5 {
		t.Errorf("ki = %+v, err = %v", ki, err)
	}
	if hc.CheckRedirect != nil {
		t.Error("the given client must not be modified")
	}
}

// リダイレクトは 10 回目のリクエストまで従い、それを超えたら止める。
func TestFetchKeyInfoRedirectLimit(t *testing.T) {
	for _, tt := range []struct {
		redirects int
		wantErr   error
	}{{9, nil}, {10, errTooManyRedirects}} {
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if n < tt.redirects {
				n++
				http.Redirect(w, r, "/key/info", http.StatusFound)
				return
			}
			fmt.Fprint(w, `{"spend": 1}`)
		}))
		_, err := fetch(srv.URL, nil)
		srv.Close()
		if !errors.Is(err, tt.wantErr) {
			t.Errorf("%d redirects: err = %v, want %v", tt.redirects, err, tt.wantErr)
		}
	}
}

func TestCheckRedirectOrigin(t *testing.T) {
	const base = "https://litellm.example.com/key/info"
	for _, tt := range []struct {
		from, to string
		same     bool
	}{
		{base, "https://litellm.example.com/other", true},
		{base, "https://litellm.example.com:443/", true},
		{base, "HTTPS://LiteLLM.example.com/", true},
		{base, "https://litellm.example.com:8443/", false},
		{base, "http://litellm.example.com/", false},
		{base, "http://litellm.example.com:443/", false},
		{base, "https://sub.litellm.example.com/", false},
		{base, "https://evil.example/", false},
		{"http://h/", "http://h:80/", true},
		{"http://h/", "https://h/", false},
		{"http://[::1]:4000/", "http://[::1]:4000/x", true},
	} {
		from, err := url.Parse(tt.from)
		if err != nil {
			t.Fatal(err)
		}
		to, err := url.Parse(tt.to)
		if err != nil {
			t.Fatal(err)
		}
		got := checkRedirect(&http.Request{URL: to}, []*http.Request{{URL: from}})
		if (got == nil) != tt.same {
			t.Errorf("%s -> %s: err = %v, want same origin %v", tt.from, tt.to, got, tt.same)
		}
	}
}

// 通信エラーは原因の種類だけを伝え、接続先が決めた文字列を含まない。
func TestRequestErrorHidesRemoteText(t *testing.T) {
	timeout := &net.OpError{Op: "read", Net: "tcp", Err: context.DeadlineExceeded}
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"timeout", timeout, "タイムアウトしました"},
		{"certificate", &tls.CertificateVerificationError{Err: errors.New(marker)}, "TLS 証明書を検証できません"},
		{"connection", refused, "dial tcp: connection refused"},
		{"plain http server", http.ErrSchemeMismatch, http.ErrSchemeMismatch.Error()},
		{"other", errors.New("malformed HTTP response " + marker), "通信に失敗しました（応答の形式が不正、または切断）"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := requestError(&url.Error{Op: "Get", URL: "https://" + marker, Err: tt.err})
			if got.Error() != "GET /key/info: "+tt.want {
				t.Errorf("got %q", got)
			}
		})
	}
}

// 実際の net/http が接続先の文字列をエラーに入れる応答（壊れた Location・HTTP でない応答・途中で切れた本文）でも出さない。
func TestFetchKeyInfoBrokenResponses(t *testing.T) {
	for name, raw := range map[string]string{
		"bad location":   "HTTP/1.1 302 Found\r\nLocation: http://%zz" + marker + "\r\nContent-Length: 0\r\n\r\n",
		"not http":       marker + " not http\r\n\r\n",
		"truncated body": "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n" + marker,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.WriteString(conn, raw)
				conn.Close()
			}))
			defer srv.Close()
			_, err := fetch(srv.URL, &http.Client{Timeout: 5 * time.Second})
			if err == nil || !strings.HasPrefix(err.Error(), "GET /key/info: 通信に失敗しました") {
				t.Errorf("err = %v", err)
			}
		})
	}
}
