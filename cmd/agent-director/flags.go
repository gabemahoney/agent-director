package main

import (
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/gabemahoney/agent-director/internal/oldnames"
	"github.com/gabemahoney/agent-director/internal/spawn"
)

// decimalIntValue implements flag.Value for an int flag read as a base-10
// integer only (strconv.ParseInt(s, 10, 0)): the integers MCP's JSON and the
// TypeScript client's String(n) can send. flag's IntVar reads base 0, so
// "010" would be 8 and "0x10", "0o7", "0b1" and "1_000" would be accepted;
// here "010" is 10 and the others fail fs.Parse, which every verb reports as
// ErrInvalidFlags (b.c4n). A leading + fails too ("+5"), as neither JSON nor
// String(n) writes one; a leading - parses, and the verb refuses a negative
// value where one is not allowed. Every int flag of this package registers
// with fs.Var(newDecimalInt(...), ...), never a flag integer helper.
type decimalIntValue int

// newDecimalInt sets *dst to def, the flag's default, and returns the
// flag.Value that stores the flag's value in *dst.
func newDecimalInt(dst *int, def int) *decimalIntValue {
	*dst = def
	return (*decimalIntValue)(dst)
}

func (d *decimalIntValue) String() string {
	if d == nil {
		return "0"
	}
	return strconv.Itoa(int(*d))
}

func (d *decimalIntValue) Set(s string) error {
	if strings.HasPrefix(s, "+") {
		return errors.New("leading + not allowed")
	}
	n, err := strconv.ParseInt(s, 10, 0)
	if errors.Is(err, strconv.ErrRange) {
		return errors.New("value out of range")
	}
	if err != nil {
		return errors.New("not a base-10 integer")
	}
	*d = decimalIntValue(n)
	return nil
}

// stringSliceValue implements flag.Value for repeated --flag X / --flag X
// arguments. The collected entries land on a backing []string the caller
// supplies via newStringSlice.
type stringSliceValue struct {
	dst *[]string
}

func newStringSlice(dst *[]string) *stringSliceValue { return &stringSliceValue{dst: dst} }

func (*stringSliceValue) IsRepeatableFlag() bool { return true }

func (s *stringSliceValue) String() string {
	if s == nil || s.dst == nil {
		return ""
	}
	return strings.Join(*s.dst, ",")
}

func (s *stringSliceValue) Set(v string) error {
	*s.dst = append(*s.dst, v)
	return nil
}

// kvSliceValue implements flag.Value for repeated --flag KEY=VALUE
// arguments. Each Set call splits on the first `=`; missing `=` is a hard
// error so a CLI typo surfaces at parse time, not at dispatch.
type kvSliceValue struct {
	dst  *map[string]string
	flag string // for error messages
}

func (*kvSliceValue) IsRepeatableFlag() bool { return true }

func newKVSlice(dst *map[string]string, flag string) *kvSliceValue {
	return &kvSliceValue{dst: dst, flag: flag}
}

func (k *kvSliceValue) String() string {
	if k == nil || k.dst == nil || *k.dst == nil {
		return ""
	}
	var b strings.Builder
	first := true
	for kk, vv := range *k.dst {
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.WriteString(kk)
		b.WriteByte('=')
		b.WriteString(vv)
	}
	return b.String()
}

func (k *kvSliceValue) Set(v string) error {
	i := strings.IndexByte(v, '=')
	if i <= 0 {
		return fmt.Errorf("%s expects KEY=VALUE, got %q", k.flag, v)
	}
	if *k.dst == nil {
		*k.dst = map[string]string{}
	}
	(*k.dst)[v[:i]] = v[i+1:]
	return nil
}

// optionalInt64Value implements flag.Value for an integer flag whose absence
// means something no value does (decide's --max-wait-ms: no bound). *dst
// stays nil until the flag is given; Set parses a base-10 int64 into a new
// value. The FlagSet's single-value guard refuses a later occurrence.
// Like decimalIntValue it refuses a leading + and words its refusals alike
// (b.c4n).
type optionalInt64Value struct {
	dst **int64
}

func (o optionalInt64Value) String() string {
	if o.dst == nil || *o.dst == nil {
		return ""
	}
	return strconv.FormatInt(**o.dst, 10)
}

func (o optionalInt64Value) Set(v string) error {
	if strings.HasPrefix(v, "+") {
		return errors.New("leading + not allowed")
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if errors.Is(err, strconv.ErrRange) {
		return errors.New("value out of range")
	}
	if err != nil {
		return errors.New("not a base-10 integer")
	}
	*o.dst = &n
	return nil
}

// optionalStringValue implements flag.Value for a string flag whose absence
// differs from every value, an empty one included (busy send's --send-mode
// and --caller-uuid): *dst stays nil until the flag is given, so the verb
// refuses a supplied empty value instead of reading it as omitted.
type optionalStringValue struct {
	dst **string
}

func (o optionalStringValue) String() string {
	if o.dst == nil || *o.dst == nil {
		return ""
	}
	return **o.dst
}

func (o optionalStringValue) Set(v string) error {
	*o.dst = &v
	return nil
}

// optionalBoolValue implements flag.Value for a boolean flag whose absence
// differs from false (busy send's --confirmed-delivery, --force and
// --confirm-from-transcripts): *dst stays nil until the flag is given, the
// bare flag is true, and --flag=false is an explicit false that reaches the
// verb.
type optionalBoolValue struct {
	dst **bool
}

func (o optionalBoolValue) IsBoolFlag() bool { return true }

func (o optionalBoolValue) String() string {
	if o.dst == nil || *o.dst == nil {
		return ""
	}
	return strconv.FormatBool(**o.dst)
}

func (o optionalBoolValue) Set(v string) error {
	b, err := strconv.ParseBool(v)
	if err != nil {
		return errors.New("not a boolean")
	}
	*o.dst = &b
	return nil
}

// The usage text of the busy-send Agent Default flags spawn, resume and
// make-template define on their own FlagSets.
const (
	sendModeUsage               = "Agent Default Send Mode, wait_turn or steer_turn; Covered Agents only, else ErrCantSend agent_not_covered"
	confirmedDeliveryUsage      = "Agent Default Confirmed Delivery (--confirmed-delivery=false is explicit); Covered Agents only, else ErrCantSend agent_not_covered"
	confirmFromTranscriptsUsage = "experimental: confirm a force from transcripts (=false is explicit); Covered Agents only, else ErrCantSend agent_not_covered"
)

// buildPermissions assembles a *spawn.Permissions from the three repeated
// flag slices. Returns nil when every slice is empty so the caller can
// leave the field unset.
func buildPermissions(allow, deny, ask []string) *spawn.Permissions {
	if len(allow) == 0 && len(deny) == 0 && len(ask) == 0 {
		return nil
	}
	return &spawn.Permissions{Allow: allow, Deny: deny, Ask: ask}
}

// flagErr is err, the error of fs.Parse, for a verb to report as
// ErrInvalidFlags: an old flag (internal/oldnames' table) whose new flag fs
// defines becomes the refusal naming the new flag (SR-4.3); any other error is
// returned as it is. Repeat checks run on each handler's local FlagSet.
func flagErr(fs *flag.FlagSet, err error) error {
	if text, ok := oldnames.RefuseFlag(fs, err); ok {
		return errors.New(text)
	}
	return err
}

// rejectUnexpectedArgs lists leftover words, including any later flags, in its refusal.
// Other flag-only handlers must call it with fs.Args() after successful Parse
// and the single-value repeat check, before validation or dispatch. Spawn (no
// -- consumed) and set-notes refuse with fixed unexpected arguments without
// values instead, because their tails may contain Notes.
func rejectUnexpectedArgs(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("unexpected arguments: %q", args)
	}
	return nil
}
