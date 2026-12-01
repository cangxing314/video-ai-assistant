package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/modelquota"
)

func main() {
	envFile := flag.String("env-file", "../.env", "local database configuration")
	id := flag.String("reservation", "", "reservation UUID to reconcile")
	tokens := flag.Int64("actual-tokens", -1, "confirmed total tokens for the reservation")
	providerID := flag.String("provider-request-id", "", "optional provider request ID from reconciliation")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	err := run(ctx, *envFile, *id, *tokens, *providerID)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, envFile, id string, tokens int64, providerID string) error {
	if id == "" && (tokens != -1 || providerID != "") {
		return errors.New("specify the reservation UUID with -reservation")
	}
	if id != "" && (uuid.Validate(id) != nil || len(id) != 36 || tokens < 0) {
		return errors.New("provide a reservation UUID and confirmed nonnegative -actual-tokens")
	}
	cfg, err := config.Load(envFile, true)
	if err != nil {
		return err
	}
	connector, err := mysql.NewConnector(cfg.MySQL)
	if err != nil {
		return err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	ledger := modelquota.New(db, config.ModelQuotaConfig{})
	output := json.NewEncoder(os.Stdout)
	output.SetIndent("", "  ")
	if id == "" {
		reservations, err := ledger.Unknown(ctx)
		if err != nil {
			return err
		}
		return output.Encode(reservations)
	}
	if err := ledger.Reconcile(ctx, id, tokens, providerID); err != nil {
		return err
	}
	return output.Encode(map[string]any{"reservation_id": id, "actual_tokens": tokens, "status": "settled"})
}
