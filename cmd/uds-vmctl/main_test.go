package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/celttechie/uds-vm-operator/pkg/cli"
)

func TestNewVersionCmd(t *testing.T) {
	cmd := newVersionCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("unexpected error executing version command: %v", err)
	}
}

func TestNewPrepCmd_MissingArgs(t *testing.T) {
	cmd := newPrepCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error executing prep without image arg, got nil")
	}
}

func TestNewPowerCmd_MissingArgs(t *testing.T) {
	cmd := newPowerCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error executing power without args, got nil")
	}
}

func TestNewInventoryCmd_Help(t *testing.T) {
	cmd := newInventoryCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"--help"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("unexpected error displaying inventory help: %v", err)
	}
	if !strings.Contains(buf.String(), "inventory") {
		t.Errorf("expected help output to mention 'inventory', got: %s", buf.String())
	}
}

func TestNewStatusCmd_JSONExecution(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/readyz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		case "/metrics":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`uds_vm_reconcile_total{status="success"} 12` + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cmd := newStatusCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{
		"--health-url", srv.URL + "/readyz",
		"--metrics-url", srv.URL + "/metrics",
		"--json",
	})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error executing status command: %v", err)
	}

	var got cli.OperatorTelemetry
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("failed to decode JSON output: %v\nraw: %s", err, buf.String())
	}
	if !got.Healthy || got.ReconcileSuccess != 12 {
		t.Errorf("unexpected status JSON: %+v", got)
	}
}
