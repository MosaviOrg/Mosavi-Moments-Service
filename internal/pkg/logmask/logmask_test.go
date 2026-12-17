package logmask

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPubkey(t *testing.T) {
	cases := map[string]string{
		"":         "",
		"abcd":     "****",
		"abcdefgh": "****",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": "0123...cdef",
		"npub1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqzz9wzz":  "npub...9wzz",
		"has space in it":          "****",
		"non-ascii-\xc3\xa9-value": "****",
	}
	for in, want := range cases {
		if got := Pubkey(in); got != want {
			t.Errorf("Pubkey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPubkeys(t *testing.T) {
	if Pubkeys(nil) != nil {
		t.Error("Pubkeys(nil) must stay nil")
	}
	got := Pubkeys([]string{"", "0123456789abcdef"})
	if len(got) != 2 || got[0] != "" || got[1] != "0123...cdef" {
		t.Errorf("Pubkeys = %v", got)
	}
}

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"":   "",
		"ok": "ok",
		"dial tcp 10.1.2.3:6379: connect: connection refused":                     "dial tcp <addr>: connect: connection refused",
		"write tcp 192.168.0.10:9001->203.0.113.7:51234: broken pipe":             "write tcp <addr>-><addr>: broken pipe",
		"dial tcp [2001:db8::1]:5432: i/o timeout":                                "dial tcp <addr>: i/o timeout",
		"[revoke] status=[a:b] done":                                              "[revoke] status=[a:b] done",
		"connect to fe80::1%eth0 failed":                                          "connect to <addr> failed",
		"connect to ::1 refused":                                                  "connect to <addr> refused",
		"host 2001:0db8:0000:0000:0000:ff00:0042:8329 down":                       "host <addr> down",
		`parse "postgres://user:secret@localhost:5432/app": invalid port`:         `parse "postgres://<redacted>": invalid port`,
		"host=db user=app password=s3cret dbname=app":                             "host=<redacted> user=<redacted> password=<redacted> dbname=<redacted>",
		"at 10:20:30 in v1.2.3.4 table posts_2026_02 id 0123456789abcdef0123abcd": "at 10:20:30 in v1.2.3.4 table posts_2026_02 id 0123456789abcdef0123abcd",
	}
	for in, want := range cases {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestError(t *testing.T) {
	if Error(nil) != "" {
		t.Error("Error(nil) must be empty")
	}
	if got := Error(errors.New("dial tcp 10.0.0.1:5432: refused")); got != "dial tcp <addr>: refused" {
		t.Errorf("Error = %q", got)
	}
}

// connectError returns a real *pgconn.ConnectError: nothing listens on port 1.
func connectError(t *testing.T, host string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgconn.Connect(ctx, "postgres://dbuser-x1:pw%40x1@"+host+":1/dbname-x1?connect_timeout=3&sslmode=disable")
	if err == nil {
		_ = conn.Close(ctx)
		t.Skip("something listens on port 1")
	}
	var ce *pgconn.ConnectError
	if !errors.As(err, &ce) {
		t.Fatalf("not a ConnectError: %T %v", err, err)
	}
	return err
}

func assertNoConnDetails(t *testing.T, text string) {
	t.Helper()
	for _, leak := range []string{"dbuser-x1", "testuser-x1", "dbname-x1", "pw@x1", "pw%40x1", "secret", "127.0.0.1", "localhost", "::1"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q leaks %q", text, leak)
		}
	}
}

func TestErrorDatabaseConnectError(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "localhost"} {
		err := connectError(t, host)
		wrapped := fmt.Errorf("check event exists 0123abcd: %w", err)

		got := Error(wrapped)
		assertNoConnDetails(t, got)
		if !strings.HasPrefix(got, "check event exists 0123abcd: failed to connect to the database: dial") ||
			!strings.Contains(got, "connection refused") {
			t.Errorf("Error(%s) = %q: want the context, the operation and the reason", host, got)
		}

		// Already formatted to text (e.g. by a library): the text rules still remove the details.
		assertNoConnDetails(t, Sanitize(wrapped.Error()))
	}
}

func TestErrorDatabaseServerAnswerKeepsSQLSTATE(t *testing.T) {
	if got := connectReason(&pgconn.PgError{Code: "28P01", Message: "password authentication failed for user \"dbuser-x1\""}); got != "SQLSTATE 28P01" {
		t.Fatalf("connectReason = %q", got)
	}
}

func TestErrorDatabaseParseConfigError(t *testing.T) {
	_, err := pgconn.ParseConfig("postgres://testuser-x1:secret@db-host-x1:notaport/dbname-x1")
	if err == nil {
		t.Fatal("ParseConfig accepted an invalid port")
	}
	got := Error(fmt.Errorf("open: %w", err))
	assertNoConnDetails(t, got)
	if strings.Contains(got, "db-host-x1") || got != "open: cannot parse the database connection string" {
		t.Errorf("Error = %q", got)
	}
}

func TestErrorHTTPClient(t *testing.T) {
	client := &http.Client{Timeout: 3 * time.Second}
	_, err := client.Get("http://test-user:password@127.0.0.1:1/api/v2/internal/revoke?token=tok-x1")
	if err == nil {
		t.Skip("something listens on port 1")
	}
	got := Error(err)
	for _, leak := range []string{"test-user", "password", "127.0.0.1", "tok-x1"} {
		if strings.Contains(got, leak) {
			t.Errorf("%q leaks %q", got, leak)
		}
	}
	if !strings.Contains(got, "/api/v2/internal/revoke") {
		t.Errorf("%q: the path should stay", got)
	}
}

func TestSanitizeConnectionTexts(t *testing.T) {
	cases := map[string]string{
		"failed to connect to `user=app database=moments`: <addr> (db.internal): dial error": "failed to connect to `<redacted>`: <addr> (<host>): dial error",
		"cannot parse `postgres://user:xxx@localhost:5432/moments`: failed to parse as URL":  "cannot parse `<redacted>`: failed to parse as URL",
		"dial redis://:secret@localhost:6379/1 failed":                                       "dial redis://<redacted> failed",
		"host=db.internal user=app password=secret dbname=moments sslmode=disable":           "host=<redacted> user=<redacted> password=<redacted> dbname=<redacted> sslmode=disable",
		"dial tcp: lookup cache.internal on 10.0.0.2:53: no such host":                       "dial tcp: lookup <host> on <addr>: no such host",
		"dial tcp: lookup cache.internal: no such host":                                      "dial tcp: lookup <host>: no such host",
		"relations lookup timed out":                                                         "relations lookup timed out",
		"recorded enter point: user=abcd...wxyz, last_post_id=01":                            "recorded enter point: user=abcd...wxyz, last_post_id=01",
		"user=**** post=x": "user=**** post=x",
		`Get "https://s3.example/b/o?X-Amz-Signature=abc": EOF`: `Get "https://s3.example/b/o?<redacted>": EOF`,
	}
	for in, want := range cases {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// A Redis or any other TCP client error is a *net.OpError quoting the remote address.
func TestErrorNetOpError(t *testing.T) {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:1", 3*time.Second)
	if err == nil {
		_ = conn.Close()
		t.Skip("something listens on port 1")
	}
	got := Error(err)
	if strings.Contains(got, "127.0.0.1") || !strings.Contains(got, "dial tcp <addr>") {
		t.Errorf("Error = %q", got)
	}
}
