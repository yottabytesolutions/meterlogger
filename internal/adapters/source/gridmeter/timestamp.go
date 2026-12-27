package gridmeter

import (
	"fmt"
	"time"
)

// parseDSMRTimestamp reads a telegram time. The W (UTC+1) or S (UTC+2) flag
// tells the two passes of the repeated hour apart when summer time ends.
// DSMR 2.2 and 3.0 send no flag; such a time is local to location.
func parseDSMRTimestamp(timestamp string, location *time.Location) (time.Time, error) {
	if len(timestamp) == dsmrTimestampLen {
		return time.ParseInLocation(dsmrTimeLayout, timestamp, location)
	}
	if len(timestamp) != dsmrTimestampLen+1 {
		return time.Time{}, fmt.Errorf("invalid timestamp length %d", len(timestamp))
	}
	zone, err := dstZone(timestamp[dsmrTimestampLen])
	if err != nil {
		return time.Time{}, err
	}
	parsed, err := time.ParseInLocation(dsmrTimeLayout, timestamp[:dsmrTimestampLen], zone)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.In(location), nil
}

func dstZone(flag byte) (*time.Location, error) {
	switch flag {
	case 'W':
		return time.FixedZone("CET", winterOffsetSeconds), nil
	case 'S':
		return time.FixedZone("CEST", summerOffsetSeconds), nil
	default:
		return nil, fmt.Errorf("invalid DST suffix %q", flag)
	}
}
