package yiban

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

func TestProviderSignSubmitUnconfirmedOnTruncatedResponse(t *testing.T) {
	up := newUpstream(t)
	var posts atomic.Int32
	full := []byte(`{"code":0,"msg":"","data":true}`)
	signIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Length", strconv.Itoa(len(full)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(full[:len(full)/2])
	}))
	t.Cleanup(signIn.Close)

	endpoints := up.endpoints()
	endpoints.SignIn = signIn.URL + "/nightAttendance/student/index/signIn"
	p := NewProvider(New(Config{Endpoints: endpoints}))

	_, err := p.Sign(context.Background(), providerSignRequest("attempt-unconfirmed"))
	if err == nil {
		t.Fatal("Sign error = nil, want ambiguous transport failure")
	}
	if !errors.Is(err, contract.ErrSubmitUnconfirmed) {
		t.Fatalf("Sign error = %v, want ErrSubmitUnconfirmed", err)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Sign error = %v, want io.ErrUnexpectedEOF", err)
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("signIn POSTs = %d, want 1", got)
	}
}

func TestProviderSignPreWriteFailureUntagged(t *testing.T) {
	up := newUpstream(t)
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	endpoints := up.endpoints()
	endpoints.SignIn = closedURL + "/nightAttendance/student/index/signIn"
	p := NewProvider(New(Config{Endpoints: endpoints}))

	_, err := p.Sign(context.Background(), providerSignRequest("attempt-refused"))
	if err == nil {
		t.Fatal("Sign error = nil, want connection refused")
	}
	if errors.Is(err, contract.ErrSubmitUnconfirmed) {
		t.Fatalf("Sign error = %v, want pre-write failure untagged", err)
	}
}

// T9：请求体完整写出之后，任何拿不到明确结果的情形都归 ErrSubmitUnconfirmed。
func TestProviderSignSubmitUnconfirmedOnNon2xx(t *testing.T) {
	up := newUpstream(t)
	up.signInStatus = http.StatusInternalServerError
	p := NewProvider(New(Config{Endpoints: up.endpoints()}))

	_, err := p.Sign(context.Background(), providerSignRequest("attempt-500"))
	if err == nil {
		t.Fatal("Sign error = nil, want ErrSubmitUnconfirmed for non-2xx after write")
	}
	if !errors.Is(err, contract.ErrSubmitUnconfirmed) {
		t.Fatalf("Sign error = %v, want ErrSubmitUnconfirmed", err)
	}
	if got := up.count("/nightAttendance/student/index/signIn"); got != 1 {
		t.Fatalf("signIn POSTs = %d, want 1", got)
	}
}

func TestProviderSignSubmitUnconfirmedOnMalformedBody(t *testing.T) {
	up := newUpstream(t)
	up.signInBody = []byte(`{"code":0`)
	p := NewProvider(New(Config{Endpoints: up.endpoints()}))

	_, err := p.Sign(context.Background(), providerSignRequest("attempt-malformed"))
	if err == nil {
		t.Fatal("Sign error = nil, want ErrSubmitUnconfirmed for unparsable body")
	}
	if !errors.Is(err, contract.ErrSubmitUnconfirmed) {
		t.Fatalf("Sign error = %v, want ErrSubmitUnconfirmed", err)
	}
	if got := up.count("/nightAttendance/student/index/signIn"); got != 1 {
		t.Fatalf("signIn POSTs = %d, want 1", got)
	}
}

func TestProviderSignSubmitUnconfirmedOnNoReceipt(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"false data", `{"code":0,"data":false}`},
		{"zero id", `{"code":0,"data":{"Id":0}}`},
		{"negative id", `{"code":0,"data":{"Id":-1}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newUpstream(t)
			up.signInBody = []byte(tc.body)
			p := NewProvider(New(Config{Endpoints: up.endpoints()}))

			_, err := p.Sign(context.Background(), providerSignRequest("attempt-noreceipt"))
			if err == nil {
				t.Fatal("Sign error = nil, want ErrSubmitUnconfirmed for code=0 without receipt")
			}
			if !errors.Is(err, contract.ErrSubmitUnconfirmed) {
				t.Fatalf("Sign error = %v, want ErrSubmitUnconfirmed", err)
			}
			if got := up.count("/nightAttendance/student/index/signIn"); got != 1 {
				t.Fatalf("signIn POSTs = %d, want 1", got)
			}
		})
	}
}

// T9：请求体写出后收到 code=999（会话失效信封）。平台是否已受理存疑
// （withSessionNoRetry 不重发正是为了避免重复提交），按未确认提交处理。
func TestProviderSignSubmitUnconfirmedOnSessionExpired(t *testing.T) {
	up := newUpstream(t)
	up.signInBody = []byte(`{"code":999,"msg":"expired"}`)
	p := NewProvider(New(Config{Endpoints: up.endpoints()}))

	_, err := p.Sign(context.Background(), providerSignRequest("attempt-expired"))
	if err == nil {
		t.Fatal("Sign error = nil, want ErrSubmitUnconfirmed for code=999 after write")
	}
	if !errors.Is(err, contract.ErrSubmitUnconfirmed) {
		t.Fatalf("Sign error = %v, want ErrSubmitUnconfirmed", err)
	}
	if got := up.count("/nightAttendance/student/index/signIn"); got != 1 {
		t.Fatalf("signIn POSTs = %d, want 1", got)
	}
}
