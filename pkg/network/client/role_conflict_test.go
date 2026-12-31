// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package client

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/cocosip/go-dicom/pkg/logging"
	"github.com/cocosip/go-dicom/pkg/network/association"
)

const ctUID, mrUID, explicitTS, implicitTS = testCTImageStorageUID, testMRImageStorageUID, testExplicitVRLittleEndianUID, testImplicitVRLittleEndianUID
const addRoleSource = "AddPresentationContextWithRoles"

type roleConflictHandler struct {
	*clientObservationRecorder
	onHandle func(slog.Record)
}

func (h *roleConflictHandler) Handle(ctx context.Context, record slog.Record) error {
	h.onHandle(record)
	return h.clientObservationRecorder.Handle(ctx, record)
}

func assertRoleWarnings(t *testing.T, recorder *clientObservationRecorder, source string) {
	t.Helper()
	recorder.mu.Lock()
	records := append([]slog.Record(nil), recorder.logs...)
	recorder.mu.Unlock()
	if source == "" {
		if len(records) != 0 {
			t.Fatalf("role warnings = %d, want 0: %#v", len(records), records)
		}
		return
	}
	if len(records) != 1 || records[0].Level != slog.LevelWarn {
		t.Fatalf("role warnings = %#v, want one warning", records)
	}
	m := map[string]slog.Value{}
	s := records[0].Message
	records[0].Attrs(func(a slog.Attr) bool { m[a.Key] = a.Value; s += a.Key + a.Value.String(); return true })
	if m["component"].String() != "network.client" || m["event"].String() != "role_selection_conflict" || m["source"].String() != source || m["resolution"].String() != "last_explicit_selection_wins" {
		t.Fatalf("warning attrs = %v", m)
	}
	if m["previous_scu_role"].Kind() != slog.KindBool || !m["previous_scu_role"].Bool() || m["previous_scp_role"].Kind() != slog.KindBool || m["previous_scp_role"].Bool() || m["scu_role"].Kind() != slog.KindBool || m["scu_role"].Bool() || m["scp_role"].Kind() != slog.KindBool || !m["scp_role"].Bool() {
		t.Fatalf("role attrs = %v", m)
	}
	if strings.Contains(s, ctUID) || strings.Contains(s, testPatientID1) || strings.Contains(s, "Private^Patient") {
		t.Fatalf("warning leaked sensitive data: %s", s)
	}
}

func roleOption(uid string, scu, scp byte) Option {
	return WithRoleSelection(association.NewRoleSelection(uid, scu, scp))
}

func roleSpecs(firstSCURole bool) []PresentationContextSpec {
	return []PresentationContextSpec{
		NewPresentationContextSpec(ctUID, firstSCURole, !firstSCURole, explicitTS),
		NewPresentationContextSpec(ctUID, false, true, implicitTS),
	}
}

func mustAddRole(t *testing.T, client *Client, uid string, scuRole, scpRole bool, syntaxes ...string) {
	t.Helper()
	for _, syntax := range syntaxes {
		if err := client.AddPresentationContextWithRoles(uid, scuRole, scpRole, syntax); err != nil {
			t.Fatalf("AddPresentationContextWithRoles() error = %v", err)
		}
	}
}

func mustAddPlain(t *testing.T, c *Client, uid string, count int) {
	t.Helper()
	for range count {
		if err := c.AddPresentationContext(uid, explicitTS); err != nil {
			t.Fatalf("AddPresentationContext() error = %v", err)
		}
	}
}

func assertAddRoleError(t *testing.T, c *Client, want error, uid string, syntaxes ...string) {
	t.Helper()
	if err := c.AddPresentationContextWithRoles(uid, false, true, syntaxes...); !errors.Is(err, want) {
		t.Fatalf("AddPresentationContextWithRoles() error = %v, want %v", err, want)
	}
}

func TestRoleSelectionConflictControls(t *testing.T) {
	noop := func(*testing.T, *Client) {}
	tests := []struct {
		name            string
		options         []Option
		run             func(t *testing.T, c *Client)
		specs           []PresentationContextSpec
		roles, contexts int
		scu, scp        byte
		warn            string
		lock            bool
	}{
		{"option conflict last wins", []Option{roleOption(ctUID, 1, 0), roleOption(ctUID, 0, 1)}, noop, nil, 1, 0, 0, 1, "WithRoleSelection", false},
		{"same option flags", []Option{roleOption(ctUID, 1, 0), roleOption(ctUID, 1, 0)}, noop, nil, 1, 0, 1, 0, "", false},
		{"different option UIDs", []Option{roleOption(ctUID, 1, 0), roleOption(mrUID, 0, 1)}, noop, nil, 2, 0, 0, 0, "", false},
		{"nil selection no-op", []Option{roleOption(ctUID, 1, 0), WithRoleSelection(nil)}, noop, nil, 1, 0, 1, 0, "", false},
		{"plain default contexts", []Option{roleOption(ctUID, 1, 0)}, func(t *testing.T, c *Client) { mustAddPlain(t, c, ctUID, 2) }, nil, 1, 2, 1, 0, "", false},
		{"add conflict last wins locked", []Option{roleOption(ctUID, 1, 0)}, func(t *testing.T, c *Client) { mustAddRole(t, c, ctUID, false, true, explicitTS, implicitTS) }, nil, 1, 2, 0, 1, addRoleSource, true},
		{"invalid add error", []Option{roleOption(ctUID, 1, 0)}, func(t *testing.T, c *Client) { assertAddRoleError(t, c, ErrInvalidPresentationContext, ctUID) }, nil, 1, 0, 1, 0, "", false},
		{"over-limit add error", []Option{roleOption(ctUID, 1, 0)}, func(t *testing.T, c *Client) {
			mustAddPlain(t, c, verificationSOPClassUID, 128)
			assertAddRoleError(t, c, ErrTooManyPresentationContexts, ctUID, implicitTS)
		}, nil, 1, 128, 1, 0, "", false},
		{"managed base option conflicts", []Option{roleOption(ctUID, 1, 0)}, noop, roleSpecs(false), 1, 2, 0, 1, addRoleSource, false},
		{"managed job contexts conflict", nil, noop, roleSpecs(true), 1, 2, 0, 1, addRoleSource, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var client *Client
			callbackFree := !tt.lock
			recorder := &clientObservationRecorder{}
			if err := logging.Configure(logging.Config{Handler: &roleConflictHandler{recorder, func(slog.Record) {
				if tt.lock && client != nil && client.mu.TryLock() {
					client.mu.Unlock()
					callbackFree = true
				}
			}}}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(logging.Disable)
			client, err := newManagedLowLevelClient(tt.options, tt.specs)
			if err != nil {
				t.Fatal(err)
			}
			tt.run(t, client)
			if !callbackFree {
				t.Fatal("logging callback invoked while client mutex was held")
			}
			rq := mustBuildAssociateRQ(t, client)
			roles := client.GetConfig().RoleSelections
			if len(roles) != tt.roles || (tt.roles == 1 && (roles[0].SCURole != tt.scu || roles[0].SCPRole != tt.scp)) || len(client.presentationContexts) != tt.contexts || len(rq.UserInformation.SCPSCURoleSelections) != tt.roles {
				t.Fatalf("roles = %#v, contexts = %d, wire = %#v", roles, len(client.presentationContexts), rq.UserInformation.SCPSCURoleSelections)
			}
			assertRoleWarnings(t, recorder, tt.warn)
		})
	}
}
