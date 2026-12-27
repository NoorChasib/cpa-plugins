// Package carry defines the request progress passed between plugin instances
// through the outbox. It contains no request or response content.
package carry

import "time"

// OpenRequest is the numbering and progress of one unfinished exchange.
type OpenRequest struct {
	RequestID    string
	NextInputSeq uint32
	NextOrdinal  uint32
	NextResponse uint32
	Responses    uint32
	BeforeAuth   bool
	BeginWritten bool
	TouchedAt    time.Time
}

// Numbering records lifecycle times in Unix nanoseconds. ClosedAt is zero
// while the request is open.
type Numbering struct {
	RequestID                               string
	NextInputSeq, NextOrdinal, NextResponse uint32
	FirstHookAt, LastHookAt                 int64
	BareStart, TakenEnd                     int64
	ClosedAt                                int64
}
