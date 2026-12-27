package sqlsink

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/yottabytesolutions/meterlogger/internal/adapters/schemastore"
	"github.com/yottabytesolutions/meterlogger/internal/domain"
)

// DucoStore implements domain.DucoRepository.
type DucoStore struct {
	db            *DB
	base          string
	insertBox     string
	insertNode    string
	insertBoxNode string
	insertValve   string
	logger        *slog.Logger
}

// NewDucoStore creates and migrates a DucoStore.
func NewDucoStore(ctx context.Context, db *DB, base string, logger *slog.Logger) (*DucoStore, error) {
	box := tableDef{name: base + "_box_general", columns: ducoBoxGeneralColumns(), device: schemastore.ColumnRFHomeID}
	node := tableDef{name: base + "_node", columns: ducoNodeColumns(), device: schemastore.ColumnNodeID}
	boxNode := tableDef{name: base + "_box_node", columns: ducoBoxNodeColumns(), device: schemastore.ColumnNodeID}
	valve := tableDef{name: base + "_valve", columns: ducoValveColumns(), device: schemastore.ColumnNodeID}
	tables := []tableDef{box, node, boxNode, valve}
	err := migrate(ctx, db, "duco", base, "create ventilation tables", tables, logger,
		addKeyMigration(db, schemastore.DucoKeyVersion, tables...))
	if err != nil {
		return nil, err
	}
	return &DucoStore{
		db:            db,
		base:          base,
		insertBox:     insertSQL(db.dialect, box),
		insertNode:    insertSQL(db.dialect, node),
		insertBoxNode: insertSQL(db.dialect, boxNode),
		insertValve:   insertSQL(db.dialect, valve),
		logger:        logger,
	}, nil
}

// StoreBoxStatus inserts duco box status.
func (s *DucoStore) StoreBoxStatus(ctx context.Context, b domain.DucoBoxStatus) error {
	_, err := s.db.db.ExecContext(
		ctx, s.insertBox,
		b.ReadingTime,
		b.General.RFHomeID,
		b.EnergyFan.ExhaustFanSpeed, b.EnergyFan.SupplyFanSpeed,
		b.EnergyFan.ExhaustFanPwmPercentage, b.EnergyFan.SupplyFanPwmPercentage,
		b.EnergyInfo.BypassStatus, b.EnergyInfo.FilterRemainingTime, b.EnergyInfo.FrostProtState,
		b.EnergyInfo.TempEHA, b.EnergyInfo.TempETA, b.EnergyInfo.TempODA, b.EnergyInfo.TempSUP,
		b.General.InstallerState, b.WeatherStation.Present,
	)
	if err != nil {
		s.logger.ErrorContext(ctx, s.db.dialect.name+": StoreBoxStatus failed", slog.Any("error", err))
	}
	return err
}

// StoreNodeData inserts duco node data into the appropriate table.
func (s *DucoStore) StoreNodeData(ctx context.Context, nodeData domain.DucoNodeStatus) error {
	switch d := nodeData.(type) {
	case domain.DucoRFSensorStatus:
		return s.storeRFSensor(ctx, d)
	case domain.DucoNodeBoxStatus:
		return s.storeBoxNode(ctx, d)
	case domain.DucoNodeBoxValveStatus:
		return s.storeValveNode(ctx, d)
	default:
		s.logger.WarnContext(ctx, s.db.dialect.name+": unknown node type, skipping",
			slog.String("type", fmt.Sprintf("%T", nodeData)))
		return nil
	}
}

func (s *DucoStore) storeRFSensor(ctx context.Context, d domain.DucoRFSensorStatus) error {
	_, err := s.db.db.ExecContext(
		ctx, s.insertNode,
		d.ReadingTime, d.Node, d.Location, d.DevType, d.Netw, d.Serialnb, d.Swversion,
		d.Mode, d.State, d.Co2, d.Temp, d.Rh, d.RssiN2M, d.RssiN2H, d.HopVia,
		d.Snsr, d.Cerr, d.Ovrl, d.Cntdwn, d.Show, d.Link,
	)
	if err != nil {
		s.logger.ErrorContext(ctx, s.db.dialect.name+": store RF sensor node failed", slog.Any("error", err))
	}
	return err
}

func (s *DucoStore) storeBoxNode(ctx context.Context, d domain.DucoNodeBoxStatus) error {
	_, err := s.db.db.ExecContext(
		ctx, s.insertBoxNode,
		d.ReadingTime, d.Node, d.Location, d.DevType, d.Netw, d.Serialnb, d.Swversion,
		d.Mode, d.State, d.Trgt, d.Actl, d.Co2, d.Temp, d.Rh,
		d.Snsr, d.Cerr, d.Ovrl, d.Cntdwn, d.Show, d.Link,
	)
	if err != nil {
		s.logger.ErrorContext(ctx, s.db.dialect.name+": store box node failed", slog.Any("error", err))
	}
	return err
}

func (s *DucoStore) storeValveNode(ctx context.Context, d domain.DucoNodeBoxValveStatus) error {
	_, err := s.db.db.ExecContext(
		ctx, s.insertValve,
		d.ReadingTime, d.Node, d.Location, d.DevType, d.Netw, d.Serialnb, d.Swversion,
		d.Mode, d.State, d.Trgt, d.Actl, d.Snsr, d.Cerr, d.Ovrl, d.Cntdwn, d.Show, d.Link,
	)
	if err != nil {
		s.logger.ErrorContext(ctx, s.db.dialect.name+": store valve node failed", slog.Any("error", err))
	}
	return err
}

// Flush is a no-op; writes auto-commit.
func (s *DucoStore) Flush(_ context.Context) error { return nil }

// Close is a no-op; the shared DB is closed via DB.Close().
func (s *DucoStore) Close() error { return nil }
