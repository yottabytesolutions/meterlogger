package service

import "time"

// storedReadings remembers the time of the last stored reading per device
// serial number. Meters repeat a reading until they have a new one, and storing
// it again would only replace the row with itself. This saves those writes; the
// databases prevent the duplicates.
type storedReadings map[string]time.Time

func (s storedReadings) contains(serial string, readingTime time.Time) bool {
	last, ok := s[serial]
	return ok && last.Equal(readingTime)
}
