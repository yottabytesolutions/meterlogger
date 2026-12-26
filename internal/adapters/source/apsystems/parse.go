package apsystems

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// Row labels on the home page. They are only present when the ECU interface
// language is set to English.
const (
	labelECUID    = "ECU ID"
	labelLifetime = "Lifetime generation"
	labelPower    = "Last System Power"
	labelOnline   = "Last Number of Inverters Online"
	labelTimeZone = "Current Time Zone"
)

// Columns of the inverter table on the realtime page.
const (
	colID = iota
	colPower
	colFrequency
	colVoltage
	colTemperature
	colReportTime
	columnCount
)

const (
	headerID     = "Inverter ID"
	noValue      = "-"
	reportLayout = "2006-01-02 15:04:05"
)

type ecuStatus struct {
	ecuID           string
	lifetimeKWh     float64
	powerW          float64
	invertersOnline int
	location        *time.Location
}

// parseHome extracts the system totals from the label/value table.
func parseHome(page []byte) (ecuStatus, error) {
	rows, err := tableRows(page)
	if err != nil {
		return ecuStatus{}, err
	}
	values := make(map[string]string, len(rows))
	for _, cells := range rows {
		if len(cells) == 2 { //nolint:mnd // label and value
			values[cells[0]] = cells[1]
		}
	}
	for _, label := range []string{labelECUID, labelLifetime, labelPower, labelOnline, labelTimeZone} {
		if values[label] == "" {
			return ecuStatus{}, fmt.Errorf("no value for %q; the ECU interface language must be English", label)
		}
	}

	var errs fieldErrors
	status := ecuStatus{
		ecuID:           values[labelECUID],
		lifetimeKWh:     parseField(&errs, labelLifetime, values[labelLifetime], number),
		powerW:          parseField(&errs, labelPower, values[labelPower], number),
		invertersOnline: parseField(&errs, labelOnline, values[labelOnline], strconv.Atoi),
		location:        parseField(&errs, labelTimeZone, values[labelTimeZone], time.LoadLocation),
	}
	return status, errors.Join(errs...)
}

// parseRealtime extracts one entry per inverter channel that has reported.
// Report times are wall-clock times in loc, the time zone the ECU is set to.
func parseRealtime(page []byte, loc *time.Location) ([]domain.InverterDetails, error) {
	rows, err := tableRows(page)
	if err != nil {
		return nil, err
	}
	header := slices.IndexFunc(rows, func(cells []string) bool {
		return len(cells) == columnCount && cells[colID] == headerID
	})
	if header < 0 {
		return nil, errors.New("inverter table not found; the ECU interface language must be English")
	}

	var channels []domain.InverterDetails
	for _, cells := range rows[header+1:] {
		if len(cells) != columnCount {
			return nil, fmt.Errorf("unexpected row %q", cells)
		}
		if cells[colPower] == noValue || cells[colReportTime] == noValue {
			continue
		}
		channel, channelErr := parseChannel(cells, loc)
		if channelErr != nil {
			return nil, fmt.Errorf("inverter %s: %w", cells[colID], channelErr)
		}
		channels = append(channels, channel)
	}
	return channels, nil
}

func parseChannel(cells []string, loc *time.Location) (domain.InverterDetails, error) {
	localTime := func(s string) (time.Time, error) { return time.ParseInLocation(reportLayout, s, loc) }

	var errs fieldErrors
	watts := parseField(&errs, "power", cells[colPower], number)
	channel := domain.InverterDetails{
		SerialNumber:      cells[colID],
		Chaneid:           parseField(&errs, "ID", cells[colID], channelNumber),
		Producing:         watts > 0,
		Operating:         true,
		Communicating:     true,
		ReportTime:        parseField(&errs, "report time", cells[colReportTime], localTime),
		LastReportedWatts: int(math.Round(watts)),
		ACVoltage:         parseField(&errs, "voltage", cells[colVoltage], optionalNumber),
		ACFrequency:       parseField(&errs, "frequency", cells[colFrequency], optionalNumber),
		TemperatureC:      int(math.Round(parseField(&errs, "temperature", cells[colTemperature], optionalNumber))),
	}
	return channel, errors.Join(errs...)
}

// fieldErrors collects the errors of parseField calls, so that a record can be
// parsed in one expression and checked once.
type fieldErrors []error

//nolint:ireturn // T is the concrete type of the parsed field
func parseField[T any](errs *fieldErrors, name, text string, parse func(string) (T, error)) T {
	value, err := parse(text)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", name, err))
	}
	return value
}

// channelNumber returns the 1-based channel of an ID such as "404000000001-B".
func channelNumber(id string) (int, error) {
	_, channel, _ := strings.Cut(id, "-")
	if len(channel) != 1 || channel[0] < 'A' || channel[0] > 'Z' {
		return 0, fmt.Errorf("no channel letter in %q", id)
	}
	return int(channel[0]-'A') + 1, nil
}

// optionalNumber is number with the "-" placeholder read as zero.
func optionalNumber(s string) (float64, error) {
	if s == noValue {
		return 0, nil
	}
	return number(s)
}

// number parses the number in a "value unit" cell such as "219 V".
func number(s string) (float64, error) {
	text, _, _ := strings.Cut(s, " ")
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("invalid number %q", s)
	}
	return value, nil
}
