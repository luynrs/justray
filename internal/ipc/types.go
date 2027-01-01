package ipc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luynrs/justray/internal/domain"
)

const (
	Timeout = 30 * time.Second       // default timeout
	Wait    = 5 * time.Second        // stop, probe
	Poll    = 50 * time.Millisecond  // retry interval
	Check   = 500 * time.Millisecond // quick check timeout
)

type Request struct {
	Version   string
	Method    string
	Arguments Arguments `json:",omitzero"`
}

var ErrElevate = errors.New("elevation required")
var ErrVersion = errors.New("version mismatch")

type Arguments struct {
	NodeID         string
	SubscriptionID string
	URL            string
	Direction      int
	Tun            *bool
	Settings       *domain.Settings `json:",omitempty"`
	Previous       *domain.Settings `json:",omitempty"` // settings before editing
	Collapsed      *bool            // nil toggles the current state
}

type Response[T any] struct {
	Version string
	Success bool
	Result  T
	Error   *Error
}

type Error struct {
	Type    string
	Message string
}

// joined errors keep their type only if they all share it
func ErrorType(err error) string {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		causes := joined.Unwrap()
		if len(causes) == 0 {
			return "failure"
		}
		kind := ErrorType(causes[0])
		for _, cause := range causes[1:] {
			if ErrorType(cause) != kind {
				return "failure"
			}
		}
		return kind
	}
	switch {
	case errors.Is(err, ErrElevate):
		return "elevation"
	case errors.Is(err, ErrVersion):
		return "mismatch"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "failure"
}

func (e *Error) Error() string { return e.Message }

func (e *Error) Is(target error) bool {
	switch target {
	case ErrElevate:
		return e.Type == "elevation"
	case ErrVersion:
		return e.Type == "mismatch"
	case context.Canceled:
		return e.Type == "canceled"
	case context.DeadlineExceeded:
		return e.Type == "timeout"
	}
	return false
}

type Subscription struct {
	SubscriptionID string
	Name           string
	NodeCount      int
	UpdatedAt      time.Time
	Traffic        domain.Traffic
	Refreshable    bool
	Refreshing     bool
	Collapsed      bool
	Warning        string
	AddedNodeID    string `json:"NodeID,omitempty"`
}

type Node struct {
	NodeID         string
	Name           string
	Protocol       string
	Transport      string `json:",omitempty"`
	Server         string
	Port           int
	SubscriptionID string

	Probed   bool   `json:",omitempty"`
	Alive    bool   `json:",omitempty"`
	Duration int    `json:",omitempty"` // milliseconds
	Probing  bool   `json:",omitempty"`
	Failure  string `json:",omitempty"`
	Error    string `json:",omitempty"`
}

func (n Node) Latency() string {
	if n.Probing || !n.Probed {
		return ""
	}
	if n.Alive {
		return fmt.Sprintf("%dms", n.Duration)
	}
	return n.Failure
}

func (n Node) Ref() domain.NodeRef {
	return domain.NodeRef{SubscriptionID: n.SubscriptionID, NodeID: n.NodeID}
}

type Status struct {
	Busy      bool
	Error     string
	Connected bool
	NodeRef   domain.NodeRef
	NodeName  string
	StartedAt time.Time
	Port      int
	Tun       bool
}

func (s Status) Uptime() time.Duration {
	if !s.Connected || s.StartedAt.IsZero() {
		return 0
	}
	return max(time.Since(s.StartedAt), 0)
}

type Snapshot struct {
	Settings      domain.Settings
	Subscriptions []Subscription
	Nodes         []Node
	Status        Status
	Selected      domain.NodeRef
}
