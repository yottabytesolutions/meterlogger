package qdb

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	qdbclient "github.com/questdb/go-questdb-client/v3"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

type SolarWriter struct {
	client *DBClient
	table  string
	logger *slog.Logger
}

func (w *SolarWriter) StoreSolarData(ctx context.Context, data domain.SolarData) error {
	err := w.client.Write(ctx, func(ctx context.Context, sender qdbclient.LineSender) error {
		return sender.Table(w.table).
			Symbol("EnvoySerialNumber", data.Gateway.Serial).
			Float64Column("ProductionWattHours", data.ProductionWh).
			Float64Column("ProductionWatt", data.Watt).
			Int64Column("PanelCount", int64(data.PanelCount)).
			At(ctx, data.ReadingTime)
	})

	errs := []error{err}
	for _, inverter := range data.Inverters {
		errs = append(errs, w.storeInverter(ctx, data.Gateway.Serial, inverter))
	}
	return errors.Join(errs...)
}

func (w *SolarWriter) storeInverter(ctx context.Context, envoySerial string, inverter domain.InverterDetails) error {
	return w.client.Write(ctx, func(ctx context.Context, sender qdbclient.LineSender) error {
		return sender.Table(w.table+"_inverters").
			Symbol("InverterSerialNumber", inverter.SerialNumber).
			StringColumn("EnvoySerialNumber", envoySerial).
			Int64Column("ChannelID", int64(inverter.Chaneid)).
			BoolColumn("Operating", inverter.Operating).
			BoolColumn("Communicating", inverter.Communicating).
			BoolColumn("Producing", inverter.Producing).
			StringColumn("Phase", inverter.Phase).
			StringColumn("Status", strings.Join(inverter.DeviceStatus, ",")).
			Int64Column("Watts", int64(inverter.LastReportedWatts)).
			Int64Column("PeakWatts", int64(inverter.MaxReportWatts)).
			Float64Column("DCVoltage", inverter.DCVoltage).
			Float64Column("DCCurrent", inverter.DCCurrent).
			Float64Column("ACVoltage", inverter.ACVoltage).
			Float64Column("ACCurrent", inverter.ACCurrent).
			Float64Column("ACFrequency", inverter.ACFrequency).
			Int64Column("TemperatureC", int64(inverter.TemperatureC)).
			Int64Column("LeadingVArs", int64(inverter.LeadingVArs)).
			Int64Column("LaggingVArs", int64(inverter.LaggingVArs)).
			Int64Column("WhToday", int64(inverter.WhToday)).
			Int64Column("WhYesterday", int64(inverter.WhYesterday)).
			Int64Column("WhWeek", int64(inverter.WhWeek)).
			Float64Column("WhLifetime", inverter.WhLifetime).
			Int64Column("RSSI", int64(inverter.RSSI)).
			Int64Column("ISSI", int64(inverter.ISSI)).
			At(ctx, inverter.ReportTime)
	})
}

func (w *SolarWriter) Flush(ctx context.Context) error {
	return w.client.Flush(ctx)
}

// NewQuestDBSolarWriter creates a solar writer. Without access to the HTTP API
// it still works, but a retry can then store an inverter report twice.
func NewQuestDBSolarWriter(
	ctx context.Context,
	client *DBClient,
	table string,
	logger *slog.Logger,
) *SolarWriter {
	err := newSQLAPI(client.cfg).replaceRowsByKey(ctx, table+"_inverters", "InverterSerialNumber")
	if err != nil {
		logger.WarnContext(ctx, "questdb: cannot prevent duplicate inverter rows", slog.Any("error", err))
	}
	return &SolarWriter{
		client: client,
		table:  table,
		logger: logger,
	}
}

func (w *SolarWriter) Close() error {
	w.client.Close()
	return nil
}
