package service

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"

	"github.com/yottabytesolutions/meterlogger/internal/domain"
	"github.com/yottabytesolutions/meterlogger/internal/metrics"
)

//nolint:gochecknoglobals // OTel tracer initialised at package level per OTel convention
var solarTracer = otel.Tracer("solar-meter-service")

type SolarLoggingService struct {
	source         domain.SolarReader
	sink           domain.SolarRepository
	interval       time.Duration
	flushInterval  time.Duration
	logger         *slog.Logger
	metrics        *metrics.Metrics
	stored         storedReadings
	availability   *DeviceAvailability
	dataFlowLogged bool
}

func NewSolarLoggingService(
	source domain.SolarReader,
	sink domain.SolarRepository,
	interval time.Duration,
	flushInterval time.Duration,
	logger *slog.Logger,
) *SolarLoggingService {
	return &SolarLoggingService{
		source:        source,
		sink:          sink,
		interval:      interval,
		flushInterval: flushInterval,
		logger:        logger,
		metrics:       metrics.NewNoop(),
		stored:        storedReadings{},
		availability:  NewDeviceAvailability("solar gateway"),
	}
}

// WithMetrics attaches Prometheus metrics to the service.
func (s *SolarLoggingService) WithMetrics(m *metrics.Metrics) *SolarLoggingService {
	s.metrics = m
	return s
}

// WithAvailability makes the service report gateway outages to a, which the
// caller registers as a readiness check.
func (s *SolarLoggingService) WithAvailability(a *DeviceAvailability) *SolarLoggingService {
	s.availability = a
	return s
}

func (s *SolarLoggingService) Start(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	flushTicker := time.NewTicker(s.flushInterval)
	defer flushTicker.Stop()
	consecutiveErrors := 0
	for {
		select {
		case <-flushTicker.C:
			err := withStoreTimeout(ctx, s.sink.Flush)
			if err != nil {
				s.logger.ErrorContext(ctx, "error flushing solar data", slog.Any("error", err))
			}
		case <-ticker.C:
			if stop := s.handleTick(ctx, &consecutiveErrors); stop {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// handleTick runs one read-and-store cycle. Returns true if the service should stop.
func (s *SolarLoggingService) handleTick(ctx context.Context, consecutiveErrors *int) bool {
	err := s.runReadAndStore(ctx)
	if !transientDeviceRead(err) {
		s.availability.answered()
	}
	if err == nil {
		*consecutiveErrors = 0
		return false
	}
	// Only a cancelled parent context means shutdown. A DeadlineExceeded from
	// a store timeout must count towards the error threshold.
	if ctx.Err() != nil {
		return true
	}
	// Restarting cannot repair an unavailable gateway. Keep polling; the
	// availability check turns readiness red while the outage lasts.
	if transientDeviceRead(err) {
		*consecutiveErrors = 0
		s.availability.unavailable(err)
		s.metrics.ReadErrorsTotal.WithLabelValues("solar").Inc()
		s.logger.WarnContext(ctx, "solar gateway unavailable; retrying next poll", slog.Any("error", err))
		return false
	}
	*consecutiveErrors++
	s.logger.ErrorContext(ctx, "error processing solar data",
		slog.Any("error", err),
		slog.Int("consecutiveErrors", *consecutiveErrors),
	)
	s.metrics.ReadErrorsTotal.WithLabelValues("solar").Inc()
	if *consecutiveErrors >= maxConsecutiveErrors {
		s.logger.ErrorContext(ctx, "solar: too many consecutive errors, terminating")
		processKiller()
		<-ctx.Done()
		return true
	}
	return false
}

func (s *SolarLoggingService) runReadAndStore(ctx context.Context) error {
	ctx, span := solarTracer.Start(ctx, "ReadAndStore")
	defer span.End()

	meterData, err := s.source.ReadSolarData(ctx)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read solar data failed")
		return deviceReadError{err}
	}

	s.metrics.ReadsTotal.WithLabelValues("solar").Inc()
	s.metrics.LastReadTime.WithLabelValues("solar").SetToCurrentTime()

	// The gateway repeats an inverter report until there is a new one.
	meterData.Inverters = slices.DeleteFunc(slices.Clone(meterData.Inverters), func(inv domain.InverterDetails) bool {
		return s.stored.contains(inv.SerialNumber, inv.ReportTime)
	})

	storeErr := withStoreTimeout(ctx, func(c context.Context) error {
		return s.sink.StoreSolarData(c, meterData)
	})
	if storeErr != nil {
		span.RecordError(storeErr)
		span.SetStatus(codes.Error, "store solar data failed")
		s.metrics.WriteErrorsTotal.WithLabelValues("multisink", "solar").Inc()
		return storeErr
	}
	for _, inv := range meterData.Inverters {
		s.stored[inv.SerialNumber] = inv.ReportTime
	}
	s.metrics.WritesTotal.WithLabelValues("multisink", "solar").Inc()
	if !s.dataFlowLogged {
		s.logger.InfoContext(ctx, "solar data flow started successfully")
		s.dataFlowLogged = true
	}
	return nil
}
