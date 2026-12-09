package codexreadiness

import "errors"

// The zero-turn contract applies to every attempt, independently of the
// pending/waiting route and whether its window contains a readiness move.
func checkZeroTurn(l Loaded, c Case) error {
	return errors.Join(
		checkZeroTurnSend(l, c),
		checkObservedStates(l, c),
		noSubmittedInput(l, c, c.After),
		noSubmittedInput(l, c, c.Ended),
		checkExit(l, c),
	)
}

func checkZeroTurnSend(l Loaded, c Case) error {
	var problems []error
	if c.Role != "zero-turn" || c.Form != "no-enter" || c.Count != nil {
		problems = append(problems, errors.New("zero-turn attempt has wrong role/form or consumed a turn"))
	}
	if len(c.Sends) == 0 {
		return errors.Join(append(problems, ErrMissing)...)
	}
	if len(c.Sends) != 1 {
		problems = append(problems, errors.New("zero-turn attempt issued extra sends"))
	}
	for index, command := range c.Sends {
		if err := checkCommandRecord(l, command); err != nil {
			problems = append(problems, err)
			continue
		}
		problems = append(problems, checkCommandEvidence(l, command))
		if len(command.Argv) < 2 || command.Argv[1] != "send-keys" || !hasArg(command.Argv, "--no-enter") || !hasArg(command.Argv, "--allow-pending") || argValue(command.Argv, "--text") != c.Prompt || argValue(command.Argv, "--instance-id") != argValue(c.Start.Argv, "--instance-id") {
			problems = append(problems, errors.New("zero-turn send has wrong input form or target"))
		}
		// Both supported routes have the same no-enter result. Missing route
		// proof must not hide an independently recorded invalid result.
		data, err := l.commandReply(command)
		problems = append(problems, err)
		if err == nil && !l.Bundle.Campaign.Contract.ResultMatches("pending", "no-enter", command, data) {
			problems = append(problems, errors.New("zero-turn send result violates no-enter profile"))
		}
		event, err := sendEvent(l, c, index)
		problems = append(problems, err)
		if err == nil && (!event.AllowPending || event.Outcome != "ok" || event.RowState != "pending" && event.RowState != "waiting") {
			problems = append(problems, errors.New("zero-turn trail contradicts allowed route/result"))
		}
	}
	return errors.Join(problems...)
}
