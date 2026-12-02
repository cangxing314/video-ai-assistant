package indexing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const vectorWriteTimeout = 10 * time.Minute

// registerVectorWrite commits a deletion target before the first remote write.
// The extra lease time covers responses lost close to the client deadline.
func registerVectorWrite(ctx context.Context, db *sql.DB, endpoint, collection string, scope transcriptBuildScope) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var video string
	err = tx.QueryRowContext(ctx, `SELECT v.id FROM videos v JOIN video_versions vv ON vv.video_id = v.id
		WHERE vv.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL FOR UPDATE`, scope.versionID, scope.ownerID).Scan(&video)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoTranscript
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO index_vector_writes (build_id, version_id, collection_name, milvus_endpoint, write_until)
		VALUES (?, ?, ?, ?, TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6)))`,
		scope.buildID, scope.versionID, collection, endpoint, int((vectorWriteTimeout+30*time.Second)/time.Second))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func completeVectorWrite(ctx context.Context, db *sql.DB, build string) error {
	_, err := db.ExecContext(ctx, "UPDATE index_vector_writes SET write_until = NULL WHERE build_id = ?", build)
	return err
}

func DeleteBuildVectors(ctx context.Context, endpoint, collection, owner, version, build string) error {
	for _, id := range []string{owner, version, build} {
		if err := uuid.Validate(id); err != nil {
			return fmt.Errorf("invalid index deletion scope: %w", err)
		}
	}
	if collection == "" {
		return errors.New("missing index collection")
	}
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return err
	}
	var existence struct{ Has *bool }
	if err := client.post(ctx, "collections/has", map[string]string{"collectionName": collection}, &existence); err != nil {
		return err
	}
	if existence.Has == nil {
		return errors.New("Milvus did not report whether the collection exists")
	}
	if !*existence.Has {
		return nil
	}
	if err := client.loadCollection(ctx, collection); err != nil {
		return err
	}
	scope := transcriptBuildScope{buildID: build, ownerID: owner, versionID: version}
	return client.post(ctx, "entities/delete", map[string]string{
		"collectionName": collection, "filter": scope.filter(),
	}, nil)
}
