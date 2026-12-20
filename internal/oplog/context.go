// Package oplog carries invocation-only operational attribution. It never
// changes a response, stores payloads, or installs a process-global current verb.
package oplog

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
)

type key struct{}

type Invocation struct {
	Logger *log.Logger
	Role   string
	Verb   string
}

func From(ctx context.Context) Invocation {
	if ctx == nil {
		return Invocation{}
	}
	v, _ := ctx.Value(key{}).(Invocation)
	return v
}

// WithInvocation accepts only internal labels; sanitize again so a malformed
// provider event cannot inject a log line or add unbounded diagnostic text.
func WithInvocation(ctx context.Context, logger *log.Logger, role, verb string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, key{}, Invocation{logger, label(role), label(verb)})
}

// Inherit retains the caller's cancellation policy while filling absent
// attribution from its immutable store/client view.
func Inherit(ctx, fallback context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if From(ctx).Logger != nil {
		return ctx
	}
	v := From(fallback)
	return context.WithValue(ctx, key{}, v)
}

func label(s string) string {
	if len(s) > 96 {
		s = s[:96]
	}
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r) {
			return r
		}
		return '_'
	}, s)
	if s == "" {
		return "unknown"
	}
	return s
}

// NewLogger opens the destination only when a slow operation actually logs,
// after releasing its lock. Failed/refused startup creates no diagnostic file.
// There is no stderr fallback: some hook stderr is provider input.
func NewLogger(path string) *log.Logger {
	if path == "" {
		return nil
	}
	return log.New(fileWriter(path), "agent-director ", log.LstdFlags)
}

type fileWriter string

func (w fileWriter) Write(p []byte) (int, error) {
	f, err := os.OpenFile(string(w), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := f.Write(p)
	return n, errors.Join(err, f.Close())
}
