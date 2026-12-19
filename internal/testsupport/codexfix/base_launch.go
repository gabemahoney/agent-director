package codexfix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// BaseLaunch freezes fe283988's inputjournal wire types for mixed-reader
// regressions. Do not replace these with aliases of the candidate's types.
type BaseLaunch struct {
	Identity struct {
		StoreID, Token, InstanceID, Socket, PaneID, Starttime, Agent, CWD string
		PID                                                               int
		LifeNumber                                                        int64
	}
	Capability struct {
		Agent, Version, SessionID, CWD, Socket, Token, InstanceID, Transcript string
		Created                                                               time.Time
		Safe, KeymapPinned                                                    bool
	}
	EvidenceDir               string
	Revision                  int64
	CurrentRequestID, Blocker string
	Confirmation              struct {
		At       time.Time `json:"at,omitempty"`
		Source   string    `json:"source,omitempty"`
		Value    string    `json:"value,omitempty"`
		Revision int64     `json:"revision,omitempty"`
	}
}

// DecodeBaseLaunch is the base revision's strict decode contract, including
// rejection of unknown nested members and trailing input. It never runs AD.
// Mixed-reader tests must reuse this decoder, independently of candidate types.
func DecodeBaseLaunch(data []byte) (BaseLaunch, error) {
	var launch BaseLaunch
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&launch); err != nil {
		return BaseLaunch{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return BaseLaunch{}, fmt.Errorf("trailing persisted launch data: %v", err)
	}
	return launch, nil
}
