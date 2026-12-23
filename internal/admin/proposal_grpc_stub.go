// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !grpc

package admin

import (
	"context"
	"errors"

	"jul/internal/config"
)

func validateGRPCMapping(context.Context, string, config.GRPCUnaryMapping) error {
	return errors.New("grpc capability not built")
}
