// Package mail sends agents' messages over SMTP.
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	netmail "net/mail"
	"slices"
	"strconv"
	"strings"
	"time"

	gomail "github.com/wneessen/go-mail"
	"github.com/wneessen/go-mail/smtp"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
)

// TLSMode says how the connection to the mail server is encrypted.
type TLSMode string

// The modes. An empty mode means TLSImplicit on port 465 and TLSStartTLS
// elsewhere.
const (
	TLSStartTLS TLSMode = "starttls" // STARTTLS is required
	TLSImplicit TLSMode = "tls"      // TLS from the first byte
	TLSNone     TLSMode = "none"     // no encryption
)

// timeout bounds each step of the talk with the server.
const timeout = 30 * time.Second

// Settings is the mail server set on the Settings screen.
type Settings struct {
	Host string
	// Port 0 means 465, 587 or 25, by TLS mode.
	Port int
	// User is empty for a server without a login.
	User     string
	Password string
	TLS      TLSMode
	// From is the sender of messages that name none.
	From string
	// To gets the messages that name no recipient.
	To []string
}

// Sender sends messages with one set of settings. It is safe for concurrent use.
type Sender struct{ settings Settings }

// New returns a sender. The settings are checked when they are used.
func New(s Settings) *Sender {
	s.To = slices.Clone(s.To)
	return &Sender{s}
}

// Message is a finished message.
type Message struct {
	From, ReplyTo string
	To, Cc, Bcc   []string
	Subject       string
	// Raw is the message as it goes over the wire. Bcc is not in it.
	Raw []byte

	msg *gomail.Msg
}

// Build makes the message without sending it. It needs no mail server, only
// a sender and a recipient, from the message or from Settings.
func (s *Sender) Build(m agent.Mail) (*Message, error) {
	if err := singleLine("subject", m.Subject); err != nil {
		return nil, err
	}
	fromText := m.From
	if strings.TrimSpace(fromText) == "" {
		fromText = s.settings.From
	}
	if strings.TrimSpace(fromText) == "" {
		return nil, errors.New("mail: no sender address; set one in Settings or in the agent's 'from' option")
	}
	from, err := addresses("from", []string{fromText})
	if err != nil {
		return nil, err
	}
	if len(from) != 1 {
		return nil, errors.New("mail: 'from' must be one address")
	}
	to, err := addresses("to", m.To)
	if err != nil {
		return nil, err
	}
	cc, err := addresses("cc", m.Cc)
	if err != nil {
		return nil, err
	}
	bcc, err := addresses("bcc", m.Bcc)
	if err != nil {
		return nil, err
	}
	if len(to)+len(cc)+len(bcc) == 0 {
		if to, err = addresses("default recipient", s.settings.To); err != nil {
			return nil, err
		}
		if len(to) == 0 {
			return nil, errors.New("mail: no recipient; set one on the agent or a default recipient in Settings")
		}
	}

	msg := gomail.NewMsg(gomail.WithNoDefaultUserAgent())
	msg.FromMailAddress(from[0])
	out := &Message{From: written(from[0]), Subject: m.Subject, msg: msg}
	for _, list := range []struct {
		from []*netmail.Address
		out  *[]string
		set  func(...string) error
	}{{to, &out.To, msg.To}, {cc, &out.Cc, msg.Cc}, {bcc, &out.Bcc, msg.Bcc}} {
		if len(list.from) == 0 {
			continue
		}
		for _, a := range list.from {
			*list.out = append(*list.out, written(a))
		}
		if err := list.set(*list.out...); err != nil {
			return nil, fmt.Errorf("mail: invalid recipient: %w", err)
		}
	}
	if strings.TrimSpace(m.ReplyTo) != "" {
		reply, err := addresses("reply-to", []string{m.ReplyTo})
		if err != nil {
			return nil, err
		}
		if len(reply) != 1 {
			return nil, errors.New("mail: 'reply-to' must be one address")
		}
		out.ReplyTo = written(reply[0])
		if err := msg.ReplyTo(out.ReplyTo); err != nil {
			return nil, fmt.Errorf("mail: invalid reply-to address: %w", err)
		}
	}
	msg.Subject(m.Subject)
	msg.SetDate()
	// The default Message-ID would carry the machine's name.
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	_, domain, _ := strings.Cut(from[0].Address, "@")
	msg.SetMessageIDWithValue(hex.EncodeToString(id) + "@" + domain)

	switch {
	case m.Text != "" && m.HTML != "":
		msg.SetBodyString(gomail.TypeTextPlain, m.Text)
		msg.AddAlternativeString(gomail.TypeTextHTML, m.HTML)
	case m.HTML != "":
		msg.SetBodyString(gomail.TypeTextHTML, m.HTML)
	default:
		msg.SetBodyString(gomail.TypeTextPlain, m.Text)
	}

	var raw bytes.Buffer
	if _, err := msg.WriteTo(&raw); err != nil {
		return nil, fmt.Errorf("mail: cannot write the message: %w", err)
	}
	out.Raw = raw.Bytes()
	return out, nil
}

// Send builds the message and hands it to the mail server.
func (s *Sender) Send(ctx context.Context, m agent.Mail) error {
	message, err := s.Build(m)
	if err != nil {
		return err
	}
	return s.deliver(ctx, message.msg)
}

// Test sends a short message to the default recipients.
func (s *Sender) Test(ctx context.Context) error {
	return s.Send(ctx, agent.Mail{
		Subject: "Gwaihir test mail",
		Text:    "This is a test mail from Gwaihir. The mail settings work.\n",
	})
}

func (s *Sender) deliver(ctx context.Context, msg *gomail.Msg) error {
	set := s.settings
	host := strings.TrimSpace(set.Host)
	if host == "" {
		return errors.New("mail: no mail server is set in Settings")
	}
	if set.Port < 0 || set.Port > 65535 {
		return fmt.Errorf("mail: invalid port %d", set.Port)
	}
	mode, port := set.TLS, set.Port
	switch mode {
	case "":
		mode = TLSStartTLS
		if port == 465 {
			mode = TLSImplicit
		}
	case TLSStartTLS, TLSImplicit, TLSNone:
	default:
		return fmt.Errorf("mail: unknown TLS mode %q", mode)
	}
	if port == 0 {
		port = map[TLSMode]int{TLSImplicit: 465, TLSStartTLS: 587, TLSNone: 25}[mode]
	}
	server := net.JoinHostPort(host, strconv.Itoa(port))
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("mail: not sent: %w", err)
	}
	limit := timeout
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, max(time.Until(deadline), time.Millisecond))
	}

	tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	// The connection is closed when ctx ends, so that no read outlives it.
	stop := func() bool { return false }
	defer func() { stop() }()
	dial := func(dialCtx context.Context, network, address string) (net.Conn, error) {
		var conn net.Conn
		var err error
		if mode == TLSImplicit {
			conn, err = (&tls.Dialer{Config: tlsConfig}).DialContext(dialCtx, network, address)
		} else {
			conn, err = (&net.Dialer{}).DialContext(dialCtx, network, address)
		}
		if err != nil {
			return nil, err
		}
		stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
		return conn, nil
	}

	options := []gomail.Option{
		gomail.WithPort(port),
		gomail.WithTimeout(limit),
		gomail.WithTLSConfig(tlsConfig),
		gomail.WithDialContextFunc(dial),
	}
	switch mode {
	case TLSImplicit:
		options = append(options, gomail.WithSSL())
	case TLSStartTLS:
		options = append(options, gomail.WithTLSPolicy(gomail.TLSMandatory))
	case TLSNone:
		options = append(options, gomail.WithTLSPolicy(gomail.NoTLS))
	}
	if set.User != "" {
		options = append(options, gomail.WithSMTPAuthCustom(&login{user: set.User, password: set.Password, host: host}))
	}

	client, err := gomail.NewClient(host, options...)
	if err != nil {
		return s.failure(ctx, "cannot set up the connection to "+server, err)
	}
	conn, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		return s.failure(ctx, "cannot connect to "+server, err)
	}
	// An error on goodbye is ignored: the server has the message by then, and
	// a retry would send it twice.
	defer func() { _ = client.CloseWithSMTPClient(conn) }()
	if err := client.SendWithSMTPClient(conn, msg); err != nil && !msg.IsDelivered() {
		return s.failure(ctx, server+" did not take the message", err)
	}
	return nil
}

// failure describes an error without the password in it.
func (s *Sender) failure(ctx context.Context, what string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("mail: %s: %w", what, ctxErr)
	}
	text := err.Error()
	if p := s.settings.Password; p != "" {
		for _, secret := range []string{
			base64.StdEncoding.EncodeToString([]byte("\x00" + s.settings.User + "\x00" + p)),
			base64.StdEncoding.EncodeToString([]byte(p)),
			p,
		} {
			text = strings.ReplaceAll(text, secret, "[password]")
		}
	}
	return fmt.Errorf("mail: %s: %s", what, text)
}

// login picks a way to log in from what the server offers. PLAIN and LOGIN
// refuse to send the password over an open connection, except to localhost.
type login struct {
	user, password, host string
	chosen               smtp.Auth
}

func (l *login) Start(server *smtp.ServerInfo) (string, []byte, error) {
	offers := func(name string) bool {
		return slices.ContainsFunc(server.Auth, func(a string) bool { return strings.EqualFold(a, name) })
	}
	switch {
	case offers("PLAIN"):
		l.chosen = smtp.PlainAuth("", l.user, l.password, l.host, false)
	case offers("LOGIN"):
		l.chosen = smtp.LoginAuth(l.user, l.password, l.host, false)
	case offers("CRAM-MD5"):
		l.chosen = smtp.CRAMMD5Auth(l.user, l.password)
	default:
		return "", nil, errors.New("the server offers no login this program knows (PLAIN, LOGIN or CRAM-MD5)")
	}
	return l.chosen.Start(server)
}

func (l *login) Next(fromServer []byte, more bool) ([]byte, error) {
	return l.chosen.Next(fromServer, more)
}

// singleLine refuses values that could add headers.
func singleLine(field, v string) error {
	if strings.ContainsAny(v, "\r\n\x00") {
		return fmt.Errorf("mail: line break in %s", field)
	}
	return nil
}

// written is the address without brackets when it has no name.
func written(a *netmail.Address) string {
	if s := a.String(); a.Name != "" || s != "<"+a.Address+">" {
		return s
	}
	return a.Address
}

// addresses parses each entry, which may be a comma-separated list.
func addresses(field string, entries []string) ([]*netmail.Address, error) {
	var out []*netmail.Address
	for _, entry := range entries {
		if err := singleLine(field, entry); err != nil {
			return nil, err
		}
		list, err := netmail.ParseAddressList(entry)
		if err != nil {
			return nil, fmt.Errorf("mail: invalid %s address %q", field, entry)
		}
		out = append(out, list...)
	}
	return out, nil
}
