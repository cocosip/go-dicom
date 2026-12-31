// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package server

import (
	"context"
	"testing"
	"time"

	"github.com/cocosip/go-dicom/pkg/dicom/codec"
	"github.com/cocosip/go-dicom/pkg/dicom/transfer"
	"github.com/cocosip/go-dicom/pkg/imaging/transcode"
	"github.com/cocosip/go-dicom/pkg/network/association"
	"github.com/cocosip/go-dicom/pkg/network/dimse"
	"github.com/cocosip/go-dicom/pkg/network/service"
	"github.com/cocosip/go-dicom/pkg/network/status"
)

const testVerificationSOPClassUID = "1.2.840.10008.1.1"

func TestNew(t *testing.T) {
	server := New()

	if server == nil {
		t.Fatal("New() returned nil")
	}

	// Verify default configuration
	config := server.GetConfig()
	if config.Port != 104 {
		t.Errorf("Expected Port 104, got %d", config.Port)
	}
	if config.MaxPDULength != 16384 {
		t.Errorf("Expected MaxPDULength 16384, got %d", config.MaxPDULength)
	}
	if config.AssociationTimeout != 10*time.Second {
		t.Errorf("Expected AssociationTimeout 10s, got %v", config.AssociationTimeout)
	}
	if config.RequestTimeout != 30*time.Second {
		t.Errorf("Expected RequestTimeout 30s, got %v", config.RequestTimeout)
	}
	if config.TransportReadTimeout != service.DefaultReadTimeout {
		t.Errorf("Expected TransportReadTimeout %v, got %v", service.DefaultReadTimeout, config.TransportReadTimeout)
	}
	if config.TransportWriteTimeout != 30*time.Second {
		t.Errorf("Expected TransportWriteTimeout 30s, got %v", config.TransportWriteTimeout)
	}
	if config.ImplementationClassUID != association.DefaultImplementationClassUID {
		t.Errorf("Expected default ImplementationClassUID %q, got %q", association.DefaultImplementationClassUID, config.ImplementationClassUID)
	}
	if config.ImplementationVersionName != association.DefaultImplementationVersionName {
		t.Errorf("Expected default ImplementationVersionName %q, got %q", association.DefaultImplementationVersionName, config.ImplementationVersionName)
	}
	if config.TranscodeManager == nil {
		t.Fatal("default server has no transcode Manager")
	}
	if !config.ConvertWrongLengthToUN {
		t.Fatal("default server ConvertWrongLengthToUN = false, want true")
	}
}

func TestConvertWrongLengthToUNPropagation(t *testing.T) {
	server := New()
	if server.serviceSettings().DisableConvertWrongLengthToUN {
		t.Fatal("default server service settings did not enable ConvertWrongLengthToUN")
	}
	server = New(WithConvertWrongLengthToUN(false))
	if server.GetConfig().ConvertWrongLengthToUN {
		t.Fatal("WithConvertWrongLengthToUN(false) did not update server config")
	}
	if !server.serviceSettings().DisableConvertWrongLengthToUN {
		t.Fatal("WithConvertWrongLengthToUN(false) did not reach service settings")
	}
}

func TestNewUsesConfiguredTranscodeManager(t *testing.T) {
	manager, err := transcode.NewManager(codec.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	server := New(WithTranscodeManager(manager))
	if server.GetConfig().TranscodeManager != manager {
		t.Fatal("New did not retain the configured transcode Manager")
	}
}

func TestNewUsesConfiguredTransferSyntaxRegistry(t *testing.T) {
	registry := transfer.NewRegistry()
	server := New(WithTransferSyntaxRegistry(registry))
	if server.GetConfig().TransferSyntaxRegistry != registry {
		t.Fatal("New did not retain the configured Transfer Syntax Registry")
	}
}

func TestNewWithOptions(t *testing.T) {
	server := New(
		WithPort(11112),
		WithMaxPDULength(32768),
		WithAssociationTimeout(15*time.Second),
		WithRequestTimeout(60*time.Second),
		WithTransportReadTimeout(20*time.Second),
		WithTransportWriteTimeout(25*time.Second),
		WithImplementationClassUID("1.2.3.4.5"),
		WithImplementationVersionName("TEST-1.0"),
		WithMaxConnections(10),
	)

	config := server.GetConfig()
	if config.Port != 11112 {
		t.Errorf("Expected Port 11112, got %d", config.Port)
	}
	if config.MaxPDULength != 32768 {
		t.Errorf("Expected MaxPDULength 32768, got %d", config.MaxPDULength)
	}
	if config.AssociationTimeout != 15*time.Second {
		t.Errorf("Expected AssociationTimeout 15s, got %v", config.AssociationTimeout)
	}
	if config.RequestTimeout != 60*time.Second {
		t.Errorf("Expected RequestTimeout 60s, got %v", config.RequestTimeout)
	}
	if config.TransportReadTimeout != 20*time.Second {
		t.Errorf("Expected TransportReadTimeout 20s, got %v", config.TransportReadTimeout)
	}
	if config.TransportWriteTimeout != 25*time.Second {
		t.Errorf("Expected TransportWriteTimeout 25s, got %v", config.TransportWriteTimeout)
	}
	if config.ImplementationClassUID != "1.2.3.4.5" {
		t.Errorf("Expected ImplementationClassUID '1.2.3.4.5', got '%s'", config.ImplementationClassUID)
	}
	if config.ImplementationVersionName != "TEST-1.0" {
		t.Errorf("Expected ImplementationVersionName 'TEST-1.0', got '%s'", config.ImplementationVersionName)
	}
	if config.MaxConnections != 10 {
		t.Errorf("Expected MaxConnections 10, got %d", config.MaxConnections)
	}
}

func TestSetHandlers(_ *testing.T) {
	server := New()

	// Set C-ECHO handler
	server.SetCEchoHandler(func(_ context.Context, req *dimse.CEchoRequest) (*dimse.CEchoResponse, error) {
		return dimse.NewCEchoResponseFromRequest(req, status.Success), nil
	})

	// Set C-STORE handler
	server.SetCStoreHandler(func(_ context.Context, req *dimse.CStoreRequest) (*dimse.CStoreResponse, error) {
		return dimse.NewCStoreResponseFromRequest(req, status.Success), nil
	})

	// Set C-FIND handler
	server.SetCFindHandler(func(_ context.Context, operation service.CFindOperation) error {
		return operation.SendFinal(status.Success)
	})

	// Note: Handlers are now stored as service options and cannot be directly verified.
	// They will be tested through integration tests that actually invoke the handlers.
}

func TestIsRunning(t *testing.T) {
	server := New()

	if server.IsRunning() {
		t.Error("Expected IsRunning() to return false initially")
	}
}

func TestActiveConnections(t *testing.T) {
	server := New()

	if server.ActiveConnections() != 0 {
		t.Errorf("Expected 0 active connections initially, got %d", server.ActiveConnections())
	}
}

func TestBuildUserInformation(t *testing.T) {
	server := New(
		WithMaxPDULength(32768),
		WithImplementationClassUID("1.2.3.4.5"),
		WithImplementationVersionName("TEST-1.0"),
	)

	userInfo := server.buildUserInformation()

	if userInfo.MaximumLength != 32768 {
		t.Errorf("Expected MaximumLength 32768, got %d", userInfo.MaximumLength)
	}
	if userInfo.ImplementationClassUID != "1.2.3.4.5" {
		t.Errorf("Expected ImplementationClassUID '1.2.3.4.5', got '%s'", userInfo.ImplementationClassUID)
	}
	if userInfo.ImplementationVersionName != "TEST-1.0" {
		t.Errorf("Expected ImplementationVersionName 'TEST-1.0', got '%s'", userInfo.ImplementationVersionName)
	}
}

func TestShutdownWhenNotRunning(t *testing.T) {
	server := New()

	ctx := context.Background()
	err := server.Shutdown(ctx)
	if err != nil {
		t.Errorf("Shutdown() should not return error when not running, got: %v", err)
	}
}
