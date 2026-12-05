package subscription

import (
	"context"
	"net/http"

	"github.com/sagernet/sing-box/log"
)

type Service struct {
	device http.Header
	slots  chan struct{}
}

func New(ctx context.Context) *Service {
	device, err := headers(ctx)
	if err != nil {
		log.Warn("cannot read device headers: ", err)
	}
	return &Service{device: device, slots: make(chan struct{}, 8)}
}
