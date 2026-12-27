package apsystems

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

const (
	dayPath    = "/index.php/realtimedata/old_power_graph"
	energyPath = "/index.php/realtimedata/old_energy_graph"

	periodMonth = "monthly"
	periodYear  = "yearly"

	// The ECU can miss months of data, so one empty year does not mark the
	// start of its history.
	emptyYearsBeforeStart = 2

	// maxHistoryYears bounds the search for the start of the history on an ECU
	// that answers every year with production.
	maxHistoryYears = 40

	dayLabelLayout = "01/02"

	// historyPause keeps the ECU, a small embedded computer, responsive while
	// thousands of days are read.
	historyPause = time.Second
)

type dayResponse struct {
	Power []struct {
		TimeMillis int64   `json:"time"`
		Watt       float64 `json:"each_system_power"`
	} `json:"power"`
	EnergyKWh json.Number `json:"today_energy"`
}

type energyResponse struct {
	Energy []struct {
		Date string  `json:"date"`
		KWh  float64 `json:"energy"`
	} `json:"energy"`
}

// ReadSolarHistory implements domain.SolarHistoryReader.
func (r *ECUReader) ReadSolarHistory(ctx context.Context) (domain.SolarHistory, error) {
	homePage, err := r.get(ctx, homePath)
	if err != nil {
		return domain.SolarHistory{}, err
	}
	status, err := parseHome(homePage)
	if err != nil {
		return domain.SolarHistory{}, fmt.Errorf("parse %s: %w", homePath, err)
	}

	today := domain.DateOf(time.Now().In(status.location))
	first, err := r.firstMonth(ctx, today)
	if err != nil {
		return domain.SolarHistory{}, err
	}
	return domain.SolarHistory{
		GatewaySerial: status.ecuID,
		Location:      status.location,
		First:         first,
		LifetimeWh:    status.lifetimeKWh * wattHoursPerKWh,
	}, nil
}

// firstMonth returns the first day of the oldest month with production, or
// today without any production. A year that reveals no older month counts as
// empty, which also ends the search on an ECU that ignores the requested date.
func (r *ECUReader) firstMonth(ctx context.Context, today domain.Date) (domain.Date, error) {
	first := today
	until := today
	for emptyYears := 0; emptyYears < emptyYearsBeforeStart && today.Year-until.Year < maxHistoryYears; until.Year-- {
		months, err := r.energy(ctx, periodYear, until)
		if err != nil {
			return domain.Date{}, err
		}
		oldest, err := oldestProduction(months, first)
		if err != nil {
			return domain.Date{}, err
		}
		emptyYears++
		if oldest.Before(first) {
			first = oldest
			emptyYears = 0
		}
	}
	return first, nil
}

func oldestProduction(months energyResponse, oldest domain.Date) (domain.Date, error) {
	for _, entry := range months.Energy {
		if entry.KWh <= 0 {
			continue
		}
		month, err := time.Parse("2006/01", entry.Date)
		if err != nil {
			return domain.Date{}, fmt.Errorf("parse month: %w", err)
		}
		if date := domain.DateOf(month); date.Before(oldest) {
			oldest = date
		}
	}
	return oldest, nil
}

// ReadSolarDay reads the five-minute power samples and the production of a day.
// The ECU answers "no data" for days it did not record, so an empty day is
// checked against the production per day that it lists separately.
func (r *ECUReader) ReadSolarDay(
	ctx context.Context, date domain.Date, loc *time.Location,
) (domain.SolarDay, error) {
	response, err := postHistory[dayResponse](ctx, r, dayPath, url.Values{"date": {date.String()}})
	if err != nil {
		return domain.SolarDay{}, err
	}
	kWh, err := response.EnergyKWh.Float64()
	if err != nil {
		return domain.SolarDay{}, fmt.Errorf("%w: parse production: %w", domain.ErrSolarDayUnusable, err)
	}

	if len(response.Power) == 0 && kWh == 0 {
		if err = r.confirmNoProduction(ctx, date); err != nil {
			return domain.SolarDay{}, err
		}
	}

	samples := make([]domain.PowerSample, 0, len(response.Power))
	for _, sample := range response.Power {
		samples = append(samples, domain.PowerSample{
			Time: time.UnixMilli(sample.TimeMillis).In(loc), Watt: sample.Watt,
		})
	}
	return domain.NewSolarDay(date, loc, kWh*wattHoursPerKWh, samples)
}

func (r *ECUReader) confirmNoProduction(ctx context.Context, date domain.Date) error {
	days, err := r.energy(ctx, periodMonth, date)
	if err != nil {
		return err
	}
	label := date.Start(time.UTC).Format(dayLabelLayout)
	understood := len(days.Energy) == 0
	for _, entry := range days.Energy {
		if entry.Date == label && entry.KWh > 0 {
			return fmt.Errorf("%w: no data for %s, but %.2f kWh listed", domain.ErrSolarDayUnusable, date, entry.KWh)
		}
		if _, parseErr := time.Parse(dayLabelLayout, entry.Date); parseErr == nil {
			understood = true
		}
	}
	if !understood {
		return fmt.Errorf("%w: cannot confirm that %s has no data: no day label like %q listed",
			domain.ErrSolarDayUnusable, date, label)
	}
	return nil
}

func (r *ECUReader) energy(ctx context.Context, period string, until domain.Date) (energyResponse, error) {
	return postHistory[energyResponse](
		ctx, r, energyPath, url.Values{"date": {until.String()}, "period": {period}},
	)
}

// postHistory marks an answer that is not the expected JSON as unusable for the
// requested day. An ECU that did not answer says nothing about the day.
//
//nolint:ireturn // T is the concrete type of the answer
func postHistory[T any](ctx context.Context, r *ECUReader, path string, form url.Values) (T, error) {
	var response T
	select {
	case <-time.After(r.historyPause):
	case <-ctx.Done():
		return response, ctx.Err()
	}
	body, err := r.fetch(ctx, http.MethodPost, path, strings.NewReader(form.Encode()))
	if err != nil {
		return response, err
	}
	if err = json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("%w: %s for %s is not the expected JSON: %w",
			domain.ErrDeviceUnavailable, path, form.Get("date"), err)
	}
	return response, nil
}
