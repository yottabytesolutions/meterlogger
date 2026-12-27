package multisink

import (
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// inverterReports remembers the last report of every inverter that one sink
// has stored. Microinverters report over powerline roughly every five minutes,
// staggered, so a faster poll sees the same report several times.
//
// The state is in memory. After a restart the current report of each inverter
// is stored once more, at its true report time.
type inverterReports map[string]time.Time

// isNew reports whether the inverter has reported since the last stored report.
// A zero ReportTime counts as a report at the zero instant.
func (r inverterReports) isNew(inverter domain.InverterDetails) bool {
	last, seen := r[inverter.SerialNumber]
	return !seen || inverter.ReportTime.After(last)
}

func (r inverterReports) markStored(inverter domain.InverterDetails) {
	r[inverter.SerialNumber] = inverter.ReportTime
}
