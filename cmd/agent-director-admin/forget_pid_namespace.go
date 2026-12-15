package main

import (
	"context"
	"errors"
	"flag"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

func forgetPIDNamespaceHandler(o clisetup.Overrides, args []string) error {
	var options adminapi.ForgetPIDNamespaceOptions
	fs := forgetPIDNamespaceFlagSet(&options)
	if done, err := parseFlags(fs, args); done {
		return err
	}
	if err := adminapi.CheckPIDNamespaceSyntax(options.PIDNamespace); err != nil {
		return writeError(errInvalidFlags, err.Error())
	}
	result, err := adminapi.ForgetPIDNamespace(context.Background(), o.StorePath, options)
	if err != nil {
		var refusal *adminapi.PIDNamespaceForgetRefusal
		if errors.As(err, &refusal) {
			return writeErrorDetails("ErrPIDNamespaceForgetRefused", err.Error(), struct {
				Refusal *adminapi.PIDNamespaceForgetRefusal `json:"refusal"`
			}{refusal})
		}
		var malformed *config.ConfigError
		if errors.As(err, &malformed) {
			return writeError("ErrConfigMalformed", err.Error())
		}
		name, description := errnames.Classify(err)
		if name == "ErrInternal" {
			name = clisetup.NewOpenError(err).Name
		}
		return writeError(name, errnames.TrimNamePrefix(name, description))
	}
	return writeJSON(result)
}

// Share the grammar between suffix-global scanning and the actual handler.
func forgetPIDNamespaceFlagSet(options *adminapi.ForgetPIDNamespaceOptions) *flag.FlagSet {
	fs := flag.NewFlagSet("forget-pid-namespace", flag.ContinueOnError)
	fs.StringVar(&options.PIDNamespace, "pid-namespace", "", "recorded pid namespace")
	fs.BoolVar(&options.CheckOnly, "check-only", false, "check without changing rows")
	fs.VisitAll(clisetup.TrackSingleFlag)
	return fs
}
