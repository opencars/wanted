package main

import (
	"flag"
	"time"

	_ "github.com/lib/pq"
	"github.com/opencars/govdata"

	"github.com/opencars/seedwork/logger"
	"github.com/opencars/wanted/pkg/bom"
	"github.com/opencars/wanted/pkg/config"
	"github.com/opencars/wanted/pkg/domain/model"
	"github.com/opencars/wanted/pkg/store/postgres"
	"github.com/opencars/wanted/pkg/worker"
)

func main() {
	var path string

	flag.StringVar(&path, "config", "./config/config.yaml", "Path to the configuration file")

	flag.Parse()

	// Get configuration.
	conf, err := config.New(path)
	if err != nil {
		logger.Fatalf("failed to read config: %s", err)
	}

	logger.NewLogger(logger.LogLevel(conf.Log.Level), conf.Log.Mode == "dev")

	// Register postgres adapter.
	db, err := postgres.New(conf)
	if err != nil {
		logger.Fatalf("failed to connect to postgres: %s", err)
	}

	w := worker.New()
	if err := w.Load(db); err != nil {
		logger.Fatalf("failed to start worker: %s", err)
	}

	last, err := db.Revision().Last()
	if err != nil {
		logger.Fatalf("failed to postgres: %s", err)
	}

	logger.Infof("Last revision: %s", last.ID)
	// Stored revisions have second precision; the API now returns microseconds.
	revisions := govdata.Subscribe(conf.Worker.ResourceID, last.CreatedAt.Add(time.Second))

	// Listen for new revisions.
	for revision := range revisions {
		record := model.RevisionFromGov(&revision)

		logger.WithFields(logger.Fields{
			"revision": record.ID,
		}).Infof("Started processing revision")

		body, err := govdata.Download(record.URL)
		if err != nil {
			logger.WithFields(logger.Fields{
				"revision": record.ID,
			}).Fatalf("govadata failed: %s", err)
		}

		reader, err := bom.NewReader(body)
		if err != nil {
			logger.WithFields(logger.Fields{
				"revision": revision,
				"err":      err,
			}).Errorf("Broken bom encoding. Skipped")
			continue
		}

		added, removed, err := w.Parse(record.ID, reader)
		if err == worker.ErrEmptyArr {
			logger.WithFields(logger.Fields{
				"revision": revision,
			}).Errorf("Revision is empty. Skipped")
			continue
		}

		if err != nil {
			logger.WithFields(logger.Fields{
				"revision": revision,
				"err":      err,
			}).Errorf("Revision is broken. Skipped")
			continue
		}

		if err := body.Close(); err != nil {
			logger.WithFields(logger.Fields{
				"revision": revision,
				"err":      err,
			}).Errorf("Failed to close body. Skipped")
			continue
		}

		record.Added = len(added)
		record.Removed = len(removed)

		// Save vehicles and revision.
		if err := db.Vehicle().Create(record, added, removed); err != nil {
			logger.WithFields(logger.Fields{
				"revision": revision,
			}).Fatalf("failed to create vehicle: %s", err)
		}

		logger.WithFields(logger.Fields{
			"revision": record.ID,
			"added":    len(added),
			"removed":  len(removed),
		}).Infof("Finished processing revision")
	}
}
