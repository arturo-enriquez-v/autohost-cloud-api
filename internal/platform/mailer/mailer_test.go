// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package mailer

import (
	"bufio"
	"context"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"
)

// fakeSMTP answers a plain SMTP session (no STARTTLS) and returns what the client sent after DATA.
func fakeSMTP(t *testing.T) (addr string, got <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan string, 1)
	go func() {
		defer ln.Close()
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 fake ESMTP")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				out <- data.String()
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					say("250 queued")
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"):
				say("250-fake")
				say("250 8BITMIME")
			case strings.HasPrefix(cmd, "DATA"):
				inData = true
				say("354 go ahead")
			case strings.HasPrefix(cmd, "QUIT"):
				say("221 bye")
				out <- data.String()
				return
			default:
				say("250 ok")
			}
		}
	}()
	return ln.Addr().String(), out
}

func TestSendToLocalhostWithoutTLS(t *testing.T) {
	addr, got := fakeSMTP(t)
	host, port, _ := net.SplitHostPort(addr)
	m, err := New(Config{Host: host, Port: port, From: "AutoHost <no-reply@example.com>"})
	if err != nil {
		t.Fatal(err)
	}
	err = m.Send(context.Background(), Message{To: "ana@example.com", Subject: "Confirm your email",
		Text: "Open https://panel/verify?token=abc", HTML: "<a href=\"https://panel/verify?token=abc\">Confirm</a>"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	data := <-got
	for _, want := range []string{"To: <ana@example.com>", "Subject: Confirm your email", "multipart/alternative",
		"text/plain", "text/html", "https://panel/verify?token=abc"} {
		if !strings.Contains(data, want) {
			t.Errorf("message lacks %q:\n%s", want, data)
		}
	}
}

// A remote server without STARTTLS would get the credentials and the link in clear text.
func TestRefuseRemoteServerWithoutSTARTTLS(t *testing.T) {
	addr, _ := fakeSMTP(t)
	_, port, _ := net.SplitHostPort(addr)
	m, err := New(Config{Host: "smtp.example.com", Port: port, From: "no-reply@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	d := &net.Dialer{}
	m.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
	err = m.Send(context.Background(), Message{To: "ana@example.com", Subject: "x", Text: "x"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v, want a refusal without STARTTLS", err)
	}
}

func TestSubjectCannotInjectHeaders(t *testing.T) {
	from, _ := mail.ParseAddress("no-reply@example.com")
	to, _ := mail.ParseAddress("ana@example.com")
	msg := string(build(from, to, Message{Subject: "Hi\r\nBcc: eve@example.com", Text: "x"}, time.Now()))
	headers, _, _ := strings.Cut(msg, "\r\n\r\n")
	for _, line := range strings.Split(headers, "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), "bcc:") {
			t.Fatalf("injected header %q in:\n%s", line, headers)
		}
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	if m, err := FromEnv(); m != nil || err != nil {
		t.Fatalf("no host: %v %v", m, err)
	}
	t.Setenv("SMTP_HOST", "smtp.resend.com")
	t.Setenv("SMTP_FROM", "not an address")
	if _, err := FromEnv(); err == nil {
		t.Fatal("bad SMTP_FROM accepted")
	}
	t.Setenv("SMTP_FROM", "AutoHost <no-reply@example.com>")
	for port, implicit := range map[string]bool{"465": true, "2525": false, "": false} {
		t.Setenv("SMTP_PORT", port)
		m, err := FromEnv()
		if err != nil || m.cfg.ImplicitTLS != implicit {
			t.Errorf("SMTP_PORT=%q: implicit TLS = %v (%v), want %v", port, m.cfg.ImplicitTLS, err, implicit)
		}
	}
}
