package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	pkgapi "github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// j8zNamedConfigError supplies the approved future method around a real
// ConfigError so adapter regressions fail by assertion before that method exists.
type j8zNamedConfigError struct{ error }

func (j8zNamedConfigError) ErrorName() string { return "ErrConfigMalformed" }

func (e j8zNamedConfigError) Unwrap() error { return e.error }

// b.j8z: naming setup errors must preserve CLI prefix trimming and the
// verbatim description of an outer named/delegated outcome.
func TestWriteVerbErrorSetupPrefix(t *testing.T) {
	setup := clisetup.NewOpenError(errors.New("ErrStoreOpen: the cause"))
	for _, tc := range []struct {
		name string
		err  error
		want errorEnvelope
	}{
		{"setup", setup, errorEnvelope{ErrName: "ErrStoreOpen", ErrDescription: "the cause"}},
		{"joined setup", errors.Join(setup, nil), errorEnvelope{ErrName: "ErrStoreOpen", ErrDescription: "the cause"}},
		{"named outcome", j8zNamedConfigError{errors.New("ErrConfigMalformed: the cause")}, errorEnvelope{ErrName: "ErrConfigMalformed", ErrDescription: "ErrConfigMalformed: the cause"}},
		{"outer named outcome", j8zNamedConfigError{setup}, errorEnvelope{ErrName: "ErrConfigMalformed", ErrDescription: setup.Error()}},
		{"matching named cause", &clisetup.OpenError{Name: "ErrConfigMalformed", Err: j8zNamedConfigError{errors.New("ErrConfigMalformed: the cause")}}, errorEnvelope{ErrName: "ErrConfigMalformed", ErrDescription: "ErrConfigMalformed: the cause"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := captureEnvelope(t, func() error { return writeVerbError(tc.err) }); got != tc.want {
				t.Errorf("envelope=%+v; want %+v", got, tc.want)
			}
		})
	}
}

// b.j8z: the second MCP Client's reload refusal retains the CLI setup name,
// even when the config error becomes recognizable to direct Go callers.
func TestServeMalformedReloadKeepsOpenErrorName(t *testing.T) {
	// Serial: captureEnvelope redirects process stdout/stderr.
	path := filepath.Join(t.TempDir(), "config.toml")
	apitest.WriteKeysConfig(t, path, apitest.ConfigKeys{RelayTimeoutSeconds: -1})
	_, cause := pkgapi.New(pkgapi.Options{ConfigPath: path, StorePath: filepath.Join(t.TempDir(), "absent.db")})
	var malformed *config.ConfigError
	if !errors.As(cause, &malformed) {
		t.Fatalf("New = %v; want a real config-load failure", cause)
	}
	for _, futureName := range []bool{false, true} {
		t.Run(fmt.Sprintf("future method %t", futureName), func(t *testing.T) {
			failure := cause
			if futureName {
				failure = j8zNamedConfigError{cause}
			}
			called := false
			got := captureEnvelope(t, func() error {
				return serveHandlerWith(config.Config{}, clisetup.Overrides{}, func(pkgapi.Options) (*pkgapi.Client, error) {
					called = true
					return nil, failure
				}, []string{"--stdio"})
			})
			if want := (errorEnvelope{ErrName: "ErrStoreOpen", ErrDescription: cause.Error()}); !called || got != want {
				t.Errorf("called=%v envelope=%+v; want %+v", called, got, want)
			}
		})
	}
}

// b.j8z: a private resume recipient's malformed referenced config must keep
// its existing wire name and description when ConfigError gains ErrorName.
func TestResumeDelegateMalformedConfigKeepsEnvelope(t *testing.T) {
	// Serial: this test replaces the bridge and process stdin/HOME/stdout.
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "config.toml")
	apitest.WriteKeysConfig(t, path, apitest.ConfigKeys{RelayTimeoutSeconds: -1})
	request := resumedelegate.Request{
		RequestFormat: 1, ResponseFormat: 1,
		Params: json.RawMessage(`{"instance_id":"malformed-config-recipient"}`),
		Home:   home, StorePath: filepath.Join(home, "absent.db"), StoreID: "unopened-store",
		ConfigPath: path,
		Caller:     resumedelegate.Caller{Process: "test-caller", PID: os.Getpid()},
		Deadline:   time.Now().Add(time.Minute),
	}
	var input bytes.Buffer
	if err := resumedelegate.Encode(&input, request); err != nil {
		t.Fatal(err)
	}
	inputPath := filepath.Join(home, "request.json")
	if err := os.WriteFile(inputPath, input.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	_, expectedCause := pkgapi.New(pkgapi.Options{ConfigPath: path, StorePath: request.StorePath})
	var malformed *config.ConfigError
	if !errors.As(expectedCause, &malformed) {
		t.Fatalf("New = %v; want a real config-load failure", expectedCause)
	}
	originalBridge := resumedelegate.Resume
	for _, futureName := range []bool{false, true} {
		t.Run(fmt.Sprintf("future method %t", futureName), func(t *testing.T) {
			in, err := os.Open(inputPath)
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			previousStdin := os.Stdin
			os.Stdin = in
			t.Cleanup(func() { os.Stdin = previousStdin; resumedelegate.Resume = originalBridge })
			resumedelegate.Resume = func(r resumedelegate.Request) (json.RawMessage, error) {
				result, err := originalBridge(r) // Real recipient validation and config load.
				if futureName && err != nil {
					return result, j8zNamedConfigError{err}
				}
				return result, err
			}
			code := -1
			stdout, stderr, err := captureStdio(t, func() error {
				code = runResumeDelegation(nil)
				return nil
			})
			if err != nil || code != 0 || stderr != "" {
				t.Fatalf("private delegation: code=%d stderr=%q err=%v", code, stderr, err)
			}
			response, err := resumedelegate.DecodeResponse(strings.NewReader(stdout), 1)
			if err != nil {
				t.Fatalf("private protocol response %q: %v", stdout, err)
			}
			if response.Error == nil || response.Error.Name != "ErrInternal" || response.Error.Description != expectedCause.Error() || len(response.Error.Details) != 0 || len(response.Result) != 0 {
				t.Errorf("response=%+v error=%+v; want only ErrInternal, description=%q and no details", response, response.Error, expectedCause.Error())
			}
			if _, err := os.Stat(request.StorePath); !os.IsNotExist(err) {
				t.Errorf("recipient opened store after malformed config: %v", err)
			}
		})
	}
}
