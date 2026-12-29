package notice

import (
	"context"
	"net/http"
	"time"
)

var noticeHTTPClient = &http.Client{Timeout: 10 * time.Second}

type Notifier interface {
	Name() string
	Send(ctx context.Context, message string) error
}
