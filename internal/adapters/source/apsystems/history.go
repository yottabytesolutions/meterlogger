package apsystems

import (
	"context"
	"encoding/json"
	"errors"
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

	monthPeriodDays = 30

	// The ECU can miss months of data, so one empty year does not mark the
	// start of its history.
	emptyYearsBeforeStart = 2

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

// ReadSolarHistory lists the production of all days since the first one with
// production. The ECU leaves the day on which summer time starts out of its lists.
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
	production, err := r.dailyProduction(ctx, first, today)
	if err != nil {
		return domain.SolarHistory{}, err
	}
	return domain.SolarHistory{
		GatewaySerial: status.ecuID,
		Location:      status.location,
		First:         first,
		ProductionWh:  production,
		LifetimeWh:    status.lifetimeKWh * wattHoursPerKWh,
	}, nil
}

// firstMonth returns the first day of the oldest month with production, or
// today without any production.
func (r *ECUReader) firstMonth(ctx context.Context, today domain.Date) (domain.Date, error) {
	first := today
	until := today
	for emptyYears := 0; emptyYears < emptyYearsBeforeStart; until.Year-- {
		months, err := r.energy(ctx, periodYear, until)
		if err != nil {
			return domain.Date{}, err
		}
		emptyYears++
		for _, entry := range months.Energy {
			if entry.KWh <= 0 {
				continue
			}
			month, parseErr := time.Parse("2006/01", entry.Date)
			if parseErr != nil {
				return domain.Date{}, fmt.Errorf("parse month: %w", parseErr)
			}
			emptyYears = 0
			if date := domain.DateOf(month); date.Before(first) {
				first = date
			}
		}
	}
	return first, nil
}

func (r *ECUReader) dailyProduction(ctx context.Context, first, today domain.Date) (map[domain.Date]float64, error) {
	production := make(map[domain.Date]float64)
	for until := today; !until.Before(first); until = until.AddDays(-monthPeriodDays) {
		days, err := r.energy(ctx, periodMonth, until)
		if err != nil {
			return nil, err
		}
		for _, entry := range days.Energy {
			date, parseErr := dateUntil(entry.Date, until)
			if parseErr != nil {
				return nil, parseErr
			}
			production[date] = entry.KWh * wattHoursPerKWh
		}
	}
	return production, nil
}

// dateUntil adds the year to a "12/31" label: the last such day up to until.
func dateUntil(label string, until domain.Date) (domain.Date, error) {
	for year := until.Year; year >= until.Year-1; year-- {
		day, err := time.Parse("2006/01/02", fmt.Sprintf("%04d/%s", year, label))
		if err != nil {
			return domain.Date{}, fmt.Errorf("parse day: %w", err)
		}
		if date := domain.DateOf(day); !until.Before(date) {
			return date, nil
		}
	}
	return domain.Date{}, fmt.Errorf("day %q is not in the year before %s", label, until)
}

// ReadSolarDay reads the five-minute power samples and the production of a day.
func (r *ECUReader) ReadSolarDay(
	ctx context.Context, history domain.SolarHistory, date domain.Date,
) (domain.SolarDay, error) {
	var response dayResponse
	if err := r.postHistory(ctx, dayPath, url.Values{"date": {date.String()}}, &response); err != nil {
		return domain.SolarDay{}, err
	}
	kWh, err := response.EnergyKWh.Float64()
	if err != nil {
		return domain.SolarDay{}, fmt.Errorf("parse production: %w", err)
	}

	day := domain.SolarDay{
		GatewaySerial: history.GatewaySerial,
		Date:          date,
		Start:         date.Start(history.Location),
		ProductionWh:  kWh * wattHoursPerKWh,
		Samples:       make([]domain.PowerSample, 0, len(response.Power)),
	}
	for _, sample := range response.Power {
		at := time.UnixMilli(sample.TimeMillis).In(history.Location)
		if domain.DateOf(at) != date {
			return domain.SolarDay{}, fmt.Errorf("sample of %s does not belong to %s", at, date)
		}
		day.Samples = append(day.Samples, domain.PowerSample{Time: at, Watt: sample.Watt})
	}
	return day, nil
}

func (r *ECUReader) energy(ctx context.Context, period string, until domain.Date) (energyResponse, error) {
	var response energyResponse
	err := r.postHistory(ctx, energyPath, url.Values{"date": {until.String()}, "period": {period}}, &response)
	return response, err
}

func (r *ECUReader) postHistory(ctx context.Context, path string, form url.Values, response any) error {
	select {
	case <-time.After(r.historyPause):
	case <-ctx.Done():
		return ctx.Err()
	}
	body, err := r.fetch(ctx, http.MethodPost, path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	if err = json.Unmarshal(body, response); err != nil {
		return errors.Join(fmt.Errorf("parse %s for %s", path, form.Get("date")), err)
	}
	return nil
}
