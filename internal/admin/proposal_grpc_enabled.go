// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package admin

import (
	"context"

	"jul/internal/config"
	"jul/internal/transcode"
)

func validateGRPCMapping(ctx context.Context, path string, mapping config.GRPCUnaryMapping) error {
	return transcode.ValidatePinnedUnaryMapping(ctx, path, mapping)
}
