package notice

import (
	"context"
	"fmt"
	"mime"
	"net/smtp"
	"strings"
)

type EmailNotifier struct {
	host     string
	port     string
	username string
	password string
	from     string
	to       string // comma-separated recipients
}

func NewEmailNotifier(host, port, username, password, from, to string) *EmailNotifier {
	if port == "" {
		port = "587"
	}
	return &EmailNotifier{host: host, port: port, username: username, password: password, from: from, to: to}
}

func (e *EmailNotifier) Name() string { return "email" }

func sanitizeHeaderValue(v string) string {
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return strings.TrimSpace(v)
}

func (e *EmailNotifier) Send(_ context.Context, message string) error {
	addr := e.host + ":" + e.port
	var auth smtp.Auth
	if e.username != "" || e.password != "" {
		auth = smtp.PlainAuth("", e.username, e.password, e.host)
	}

	rawRecipients := strings.Split(e.to, ",")
	recipients := make([]string, 0, len(rawRecipients))
	for _, r := range rawRecipients {
		cleaned := sanitizeHeaderValue(r)
		if cleaned != "" {
			recipients = append(recipients, cleaned)
		}
	}
	if len(recipients) == 0 {
		return fmt.Errorf("email send: no recipients configured")
	}

	from := sanitizeHeaderValue(e.from)
	subject := mime.BEncoding.Encode("UTF-8", "【Shortlink】系统通知")
	body := fmt.Sprintf("To: %s\r\nFrom: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s",
		strings.Join(recipients, ", "), from, subject, message)

	if err := smtp.SendMail(addr, auth, from, recipients, []byte(body)); err != nil {
		return fmt.Errorf("email send: %w", err)
	}
	return nil
}
