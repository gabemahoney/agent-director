package codexreadiness

import (
	"errors"
	"fmt"
	"reflect"
)

const pausedContingencyLoadDiagnostic = "paused-goal contingency load failure is not the diagnosed RPC indentation-only failure"

// The recorded FAIL reason is not authority. Re-read the sealed artifacts and
// the current loader's semantic envelope, allowing only missing observations.
// Then establish the representation defect independently on the actual RPC.
// Future paused-load contingency cases/tests must reuse this independent proof.
func checkPausedContingencyLoad(c Campaign, root string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", pausedContingencyLoadDiagnostic, err)
		}
	}()
	l, loadErr := loadForHome(root, c.Home)
	if loadErr != nil && !isMissing(loadErr) {
		return loadErr
	}
	if !l.Attributable || l.Bundle.Goal == nil {
		return errors.Join(errors.New("original paused-goal RPC envelope unavailable"), loadErr)
	}
	rpc, err := readMatchingGoalRPC(l, l.Bundle.Goal.RPC)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(rpc.Exchanges, l.Bundle.Goal.RPC.Exchanges) {
		return errors.New("retained RPC has no indentation-only exchange difference")
	}
	return checkGoalRPC(l, rpc)
}
