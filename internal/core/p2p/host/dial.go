package host

import (
	"context"
	"errors"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
)

const BootnodeRedialSecs = 12

func (h *Host) ConnectBootnodes(ctx context.Context, bootnodes []peer.AddrInfo) {
	for _, bootnode := range bootnodes {
		if err := h.host.Connect(ctx, bootnode); err != nil {
			logger.Warn(logger.Network, "bootnode connect failed %s: %v", bootnode, err)
			continue
		}
		logger.Info(logger.Network, "connected to bootnode %s", bootnode.ID.ShortString())
	}
}

func (h *Host) StartBootnodeRedial(ctx context.Context, bootnodes []peer.AddrInfo) {
	h.tasks.Go(func() {
		ticker := time.NewTicker(BootnodeRedialSecs * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.redialBootnodes(ctx, bootnodes)
			}
		}
	})
}

func (h *Host) redialBootnodes(ctx context.Context, bootnodes []peer.AddrInfo) {
	for _, bootnode := range bootnodes {
		if h.host.Network().Connectedness(bootnode.ID) == network.Connected {
			continue
		}
		if err := h.host.Connect(ctx, bootnode); err == nil {
			logger.Info(logger.Network, "reconnected to bootnode %s", bootnode.ID.ShortString())
		}
	}
}

var errBanned = errors.New("the peer was banned a moment ago")

func (h *Host) ConnectPeer(ctx context.Context, info peer.AddrInfo) error {
	if h.isBanned(info.ID) {
		return errBanned
	}
	return h.host.Connect(ctx, info)
}
