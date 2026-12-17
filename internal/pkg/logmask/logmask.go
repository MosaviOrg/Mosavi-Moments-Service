// Package logmask shortens user identifiers before they are written to a log.
//
// Logging rule of this project: user content, keys, tokens, signatures, IP addresses and contact
// details are never logged; a user public key is logged only in the shortened form returned by Pubkey.
package logmask

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Pubkey returns the form of a user public key (hex or bech32) that may appear in a log:
// its first 4 and last 4 characters. Empty input stays empty; anything of 8 characters or fewer,
// or anything that is not plain ASCII, is fully masked.
func Pubkey(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "****"
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return "****"
		}
	}
	return s[:4] + "..." + s[len(s)-4:]
}

// Pubkeys applies Pubkey to every element of list.
func Pubkeys(list []string) []string {
	if list == nil {
		return nil
	}
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = Pubkey(s)
	}
	return out
}

// ipv4Re matches an IPv4 address with an optional port.
var ipv4Re = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b`)

// ipv6Re matches a bracketed IPv6 address with an optional port ("[2001:db8::1]:5432"), a full bare IPv6 address
// (eight groups) and a compressed one ("2001:db8::1", "::1", "fe80::1%eth0"). A clock time ("10:20:30") has neither
// eight groups nor "::" and is left alone.
var ipv6Re = regexp.MustCompile(`\[[0-9A-Fa-f.]*:[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*(?:%\w+)?\](?::\d{1,5})?` +
	`|\b(?:[0-9A-Fa-f]{1,4}:){7}[0-9A-Fa-f]{1,4}\b(?:%\w+)?` +
	`|\b[0-9A-Fa-f]{1,4}(?::[0-9A-Fa-f]{1,4})*::(?:[0-9A-Fa-f]{1,4}(?::[0-9A-Fa-f]{1,4})*)?(?:%\w+)?` +
	`|::[0-9A-Fa-f]{1,4}(?::[0-9A-Fa-f]{1,4})*\b(?:%\w+)?`)

// userinfoRe matches the credentials of a URL ("scheme://user:password@").
var userinfoRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@\s]+@`)

// connURLRe matches a whole database / Redis URL: it names the user, the host and the database.
var connURLRe = regexp.MustCompile(`(?i)\b(postgres|postgresql|redis|rediss)://[^\s"'\x60]+`)

// queryRe matches the query string of an http(s) URL, which can carry a token or a signature.
var queryRe = regexp.MustCompile(`(?i)(\bhttps?://[^\s"'\x60?]+)\?[^\s"'\x60]*`)

// quotedConnRe matches a back-quoted connection description, as quoted by the PostgreSQL driver
// (failed to connect to `user=app database=app`, cannot parse `postgres://...`).
var quotedConnRe = regexp.MustCompile("\x60[^\x60]*(?:://|user=|host=|dbname=|database=|password=)[^\x60]*\x60")

// connKeyRe matches the connection keys of a libpq-style connection string other than user (see userKeyRe).
var connKeyRe = regexp.MustCompile(`(?i)\b(password|passwd|pwd|host|hostaddr|dbname|database)=[^\s,;)]+`)

// userKeyRe matches user=<value>. The value is kept when it is already a masked public key ("abcd...wxyz", "****"),
// which this service's own log lines use; anything else (a database user) is redacted.
var userKeyRe = regexp.MustCompile(`(?i)\buser=([^\s,;)]+)`)

var maskedPubkeyRe = regexp.MustCompile(`^(?:[0-9A-Za-z]{4}\.\.\.[0-9A-Za-z]{4}|\*{4}|<[a-z]+>)$`)

// dialHostRe matches the configured host name the PostgreSQL driver prints after the dialled address
// ("<addr> (db.internal): dial error").
var dialHostRe = regexp.MustCompile(`(<addr>) \([^()\s]+\)`)

// lookupRe matches the host name of a DNS lookup error, as *net.DNSError writes it ("lookup db.internal on <addr>: no
// such host", "lookup db.internal: no such host"); other uses of the word "lookup" are left alone.
var lookupRe = regexp.MustCompile(`\blookup [^\s:]+( on |: )`)

// Sanitize returns s with network addresses, host names of connection errors and credentials replaced, for error
// texts that come from drivers and the network stack (a *net.OpError quotes the remote address, a *url.Error quotes
// the URL with its credentials and query, a connection error quotes the user, the database and the host).
// It does not shorten public keys: use Pubkey for those.
func Sanitize(s string) string {
	if s == "" {
		return s
	}
	s = quotedConnRe.ReplaceAllString(s, "\x60<redacted>\x60")
	s = connURLRe.ReplaceAllString(s, "${1}://<redacted>")
	s = userinfoRe.ReplaceAllString(s, "${1}<redacted>@")
	s = queryRe.ReplaceAllString(s, "${1}?<redacted>")
	s = connKeyRe.ReplaceAllString(s, "${1}=<redacted>")
	s = userKeyRe.ReplaceAllStringFunc(s, func(m string) string {
		if maskedPubkeyRe.MatchString(m[len("user="):]) {
			return m
		}
		return m[:len("user=")] + "<redacted>"
	})
	s = ipv4Re.ReplaceAllString(s, "<addr>")
	s = ipv6Re.ReplaceAllString(s, "<addr>")
	s = dialHostRe.ReplaceAllString(s, "${1} (<host>)")
	return lookupRe.ReplaceAllString(s, "lookup <host>${1}")
}

// Error returns the text of err that may be logged ("" for nil). A database connection error is reduced to what
// failed - the SQLSTATE of a server answer, or the network operation and its error - without the user, the database,
// the host or the connection string; the rest of the text goes through Sanitize. Use it (the package log functions
// apply it to every error argument) for any error of a database, Redis or HTTP client before it is logged.
func Error(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		text = strings.Replace(text, connectErr.Error(), "failed to connect to the database: "+connectReason(connectErr), 1)
	}
	var parseErr *pgconn.ParseConfigError
	if errors.As(err, &parseErr) {
		text = strings.Replace(text, parseErr.Error(), "cannot parse the database connection string", 1)
	}
	return Sanitize(text)
}

// connectReason returns what made a database connection fail, without any connection detail.
func connectReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "SQLSTATE " + pgErr.Code
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		reason := opErr.Op
		if opErr.Err != nil {
			reason += ": " + opErr.Err.Error()
		}
		return reason
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "connection failed"
}
