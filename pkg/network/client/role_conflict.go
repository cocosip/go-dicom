// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package client

import (
	"context"
	"log/slog"

	"github.com/cocosip/go-dicom/pkg/logging"
	"github.com/cocosip/go-dicom/pkg/network/pdu"
)

// warnRoleSelectionConflict emits a structured non-PHI warning for an explicit
// SCU/SCP role conflict; callers must hold no client mutex while it runs.
func warnRoleSelectionConflict(previous, selection *pdu.SCPSCURoleSelection, source string) {
	ctx := context.Background()
	if !logging.Enabled(ctx, slog.LevelWarn) {
		return
	}
	logging.Emit(ctx, logging.Record{
		Level:     slog.LevelWarn,
		Component: "network.client",
		Event:     "role_selection_conflict",
		Message:   "conflicting explicit role selection replaced by last explicit selection",
		Attrs: []slog.Attr{
			slog.String("source", source),
			slog.Bool("previous_scu_role", previous.SCURole != 0),
			slog.Bool("previous_scp_role", previous.SCPRole != 0),
			slog.Bool("scu_role", selection.SCURole != 0),
			slog.Bool("scp_role", selection.SCPRole != 0),
			slog.String("resolution", "last_explicit_selection_wins"),
		},
	})
}
