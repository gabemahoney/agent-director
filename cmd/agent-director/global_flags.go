package main

import (
	"errors"
	"flag"
	"io"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	pkgapi "github.com/gabemahoney/agent-director/pkg/api"
)

// parseCommandGlobalFlags resolves globals and a flag verb's help request
// before client setup. Other parse errors remain the handler's responsibility.
// Global targeting validation keeps precedence over help (b.t1b, b.51h, b.bza).
func parseCommandGlobalFlags(argv []string) (clisetup.GlobalFlags, []string, bool, error) {
	g, args, err := clisetup.ParseGlobalFlags(argv)
	if (err != nil && !clisetup.IsGlobalFlagRepeat(err)) || len(args) == 0 {
		return g, args, false, err
	}
	// Finish validating verb-position globals before reporting a prefix repeat.
	pendingGlobalRepeat := err
	verb := args[0]
	if alias, ok := verbAliases[verb]; ok {
		verb = alias
	}
	g, tail, helpRequested, err := parseVerbGlobalFlags(verb, g, args[1:])
	err = clisetup.GlobalFlagScanError(pendingGlobalRepeat, err)
	if err != nil {
		return clisetup.GlobalFlags{}, nil, false, err
	}
	return g, append([]string{args[0]}, tail...), helpRequested, nil
}

// parseVerbGlobalFlags uses each handler's FlagSet to distinguish help from
// flag values and operands, without changing the shared scanner's semantics.
func parseVerbGlobalFlags(verb string, g clisetup.GlobalFlags, args []string) (clisetup.GlobalFlags, []string, bool, error) {
	var parse func([]string) error
	var parsed bool
	var parseErr error
	// The scanner may need this parse to settle a repeat first. Reuse that
	// result rather than mutating the disposable FlagSet's Values twice.
	trialParse := func(tail []string) error {
		parsed = true
		parseErr = parse(tail)
		return parseErr
	}
	tail := args
	var err error
	switch verb {
	case "help", "version":
		g, tail, err := clisetup.ParseVerbGlobalFlags(nil, g, args, nil)
		return g, tail, false, err
	case "get-many":
		// Every post-verb word is an ID, including -- and global names.
		return g, args, false, nil
	case "trail-emit":
		g, rest, err := clisetup.ParseVerbGlobalFlags(nil, g, args, nil)
		if (err != nil && !clisetup.IsGlobalFlagRepeat(err)) || len(rest) == 0 || rest[0] != "relay-attempt" {
			return g, rest, false, err
		}
		pendingGlobalRepeat := err
		fs := trailEmitRelayAttemptFlagSet(new(string), new(string), new(string), new(int), new(int), new(string))
		g, tail, err := clisetup.ParseVerbGlobalFlags(fs, g, rest[1:], func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		})
		err = clisetup.GlobalFlagScanError(pendingGlobalRepeat, err)
		if err != nil {
			return clisetup.GlobalFlags{}, nil, false, err
		}
		return g, append([]string{rest[0]}, tail...), false, nil
	case "spawn":
		fs := spawnFlagSet(new(pkgapi.SpawnParams), new(map[string]string), new(map[string]string), new([]string), new([]string), new([]string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "status":
		fs := statusFlagSet(new(string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "send-keys":
		fs := sendKeysFlagSet(new(pkgapi.SendKeysParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "record-pane-answer":
		fs := recordPaneAnswerFlagSet(new(pkgapi.RecordPaneAnswerParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "set-notes":
		fs := setNotesFlagSet(new(pkgapi.SetNotesParams), new(string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "read-pane":
		fs := readPaneFlagSet(new(pkgapi.ReadPaneParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "make-template":
		fs := makeTemplateFlagSet(new(pkgapi.MakeTemplateParams), new(map[string]string), new(map[string]string), new([]string), new([]string), new([]string), new([]string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "list":
		fs := listFlagSet(new(pkgapi.ListParams), new(string), new([]string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "pause":
		fs := pauseFlagSet(new(pkgapi.PauseParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "decide":
		fs := decideFlagSet(new(pkgapi.DecideParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "resume":
		fs := resumeFlagSet(new(pkgapi.ResumeParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "kill":
		fs := killFlagSet(new(pkgapi.KillParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "get":
		fs := getFlagSet(new(string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "list-subagents":
		fs := listSubagentsFlagSet(new(string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "get-permission":
		fs := getPermissionFlagSet(new(pkgapi.GetPermissionParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "force-delivery":
		fs := forceDeliveryFlagSet(new(pkgapi.ForceDeliveryParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "get-force":
		fs := getForceFlagSet(new(pkgapi.GetForceParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "get-delivery":
		fs := getDeliveryFlagSet(new(pkgapi.GetDeliveryParams))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "sweep":
		fs := sweepFlagSet()
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "find-missing":
		fs := findMissingFlagSet()
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "expire":
		fs := expireFlagSet(new(string))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "serve":
		fs := serveFlagSet(new(bool))
		parse = func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		}
		g, tail, err = clisetup.ParseVerbGlobalFlags(fs, g, args, trialParse)
	case "cursor-host":
		fs := cursorHostFlagSet(new(string), new(string), new(string), new(string), new(string))
		g, tail, err := clisetup.ParseVerbGlobalFlags(fs, g, args, func(tail []string) error {
			fs.SetOutput(io.Discard)
			return fs.Parse(tail)
		})
		return g, tail, false, err
	default:
		return g, args, false, nil
	}
	if err != nil {
		return g, tail, false, err
	}
	if !parsed {
		trialParse(tail)
	}
	return g, tail, errors.Is(parseErr, flag.ErrHelp), nil
}
