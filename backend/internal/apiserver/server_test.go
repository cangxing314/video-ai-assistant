package apiserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"

	"videoassistant/backend/internal/auth"
	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/notes"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/vision"
	"videoassistant/backend/migrations"
)

const collectionsURL = "/api/v1/collections"

func TestHealthAndErrorEnvelope(t *testing.T) {
	var logs bytes.Buffer
	handler := New(nil, nil, nil, nil, nil, nil, func(context.Context) error { return errors.New("private database error") },
		slog.New(slog.NewJSONHandler(&logs, nil)), config.AgentToolsConfig{})
	wantStatus(t, request(handler, "GET", "/health/live", "", "", nil), 200)
	reply := request(handler, "GET", "/health/ready", "", "", nil)
	wantStatus(t, reply, 503)
	wantCode(t, reply, "DEPENDENCY_UNAVAILABLE")
	wantStatus(t, request(handler, "GET", collectionsURL, "", "", nil), 401)
	wantStatus(t, request(handler, "POST", "/api/v1/auth/register", "", "", map[string]string{"unknown": "field"}), 400)
	if strings.Contains(logs.String()+reply.Body.String(), "private database error") {
		t.Fatal("unexpected database error disclosure")
	}
}

func TestRequestDeadlineKeepsHTTP11ConnectionUsable(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			assertRequestDeadlineKeepsHTTP11ConnectionUsable(t, method)
		})
	}
}

func assertRequestDeadlineKeepsHTTP11ConnectionUsable(t *testing.T, method string) {
	t.Helper()
	router := gin.New()
	api := server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	originalContexts := make(chan context.Context, 1)
	router.Handle(method, "/stream", func(c *gin.Context) {
		originalContexts <- c.Request.Context()
		api.requestContext(c)
	}, func(c *gin.Context) {
		original := <-originalContexts
		if _, err := io.Copy(io.Discard, c.Request.Body); err != nil {
			t.Error(err)
		}
		c.Header("Content-Type", "text/event-stream")
		if err := writeProgress(c, "", "ready", []byte("{}")); err != nil {
			t.Error(err)
		}
		<-c.Request.Context().Done()
		// Allow a socket deadline at the same instant to cancel the original
		// connection context before the stream finishes.
		select {
		case <-original.Done():
		case <-time.After(250 * time.Millisecond):
		}
	})
	router.PATCH("/note", api.requestContext, func(c *gin.Context) {
		if err := c.Request.Context().Err(); err != nil {
			api.serviceError(c, err)
			return
		}
		var input map[string]string
		if decodeJSON(c, &input) {
			c.JSON(http.StatusOK, input)
		}
	})
	service := httptest.NewServer(router)
	defer service.Close()
	client := service.Client()
	client.Timeout = 15 * time.Second
	var input io.Reader
	if method == http.MethodPost {
		input = strings.NewReader("request body")
	}
	start, err := http.NewRequestWithContext(t.Context(), method, service.URL+"/stream", input)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.Do(start)
	if err != nil {
		t.Fatal(err)
	}
	streamData, readErr := io.ReadAll(stream.Body)
	stream.Body.Close()
	if readErr != nil || stream.StatusCode != http.StatusOK || !bytes.Contains(streamData, []byte("event: ready")) {
		t.Fatalf("stream response %d %q: %v", stream.StatusCode, streamData, readErr)
	}

	reused := false
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		reused = info.Reused
	}})
	edit, err := http.NewRequestWithContext(ctx, http.MethodPatch, service.URL+"/note", strings.NewReader(`{"title":"edited"}`))
	if err != nil {
		t.Fatal(err)
	}
	edit.Header.Set("Content-Type", "application/json")
	updated, err := client.Do(edit)
	if err != nil {
		t.Fatal(err)
	}
	defer updated.Body.Close()
	body, err := io.ReadAll(updated.Body)
	if err != nil || !reused || updated.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("edited")) {
		t.Fatalf("edit after stream deadline, reused=%v: HTTP %d %s (%v)", reused, updated.StatusCode, body, err)
	}
}

func TestDatabaseMigrations(t *testing.T) {
	t.Run("empty schema and rerun", func(t *testing.T) {
		db := testDatabase(t)
		for range 2 {
			if err := migrations.Apply(t.Context(), db); err != nil {
				t.Fatal(err)
			}
		}
		if err := migrations.Check(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("upgrade the initial schema without losing data", func(t *testing.T) {
		db := testDatabase(t)
		source, err := os.ReadFile("../../migrations/000001_initial.up.sql")
		if err != nil {
			t.Fatal(err)
		}
		dbExec(t, db, string(source))
		id := uuid.NewString()
		dbExec(t, db, "INSERT INTO users (id, account, password_hash) VALUES (?, 'legacy-user', 'fixture')", id)
		if err := migrations.Apply(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		var account string
		if err := db.QueryRow("SELECT account FROM users WHERE id = ?", id).Scan(&account); err != nil || account != "legacy-user" {
			t.Fatalf("legacy account after migration: %q, %v", account, err)
		}
		dbExec(t, db, "UPDATE schema_migrations SET dirty = TRUE WHERE name LIKE '000002%'")
		if err := migrations.Apply(t.Context(), db); err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Fatalf("expected dirty migration to stop retry: %v", err)
		}
		if err := migrations.Check(t.Context(), db); err == nil {
			t.Fatal("dirty migration must prevent API startup")
		}
	})
	t.Run("incomplete unmanaged schema is rejected", func(t *testing.T) {
		db := testDatabase(t)
		dbExec(t, db, "CREATE TABLE users (id VARCHAR(36) PRIMARY KEY)")
		if err := migrations.Apply(t.Context(), db); err == nil || !strings.Contains(err.Error(), "only part") {
			t.Fatalf("expected partially initialized schema to be rejected: %v", err)
		}
	})
	t.Run("queue migration keeps existing events runnable", func(t *testing.T) {
		db := testDatabase(t)
		for _, name := range []string{"000001_initial.up.sql", "000002_collections_and_imports.up.sql"} {
			source, err := os.ReadFile("../../migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			source = bytes.ReplaceAll(source, []byte("\r\n"), []byte("\n"))
			dbExec(t, db, string(source))
			dbExec(t, db, "CREATE TABLE IF NOT EXISTS schema_migrations (name VARCHAR(191) PRIMARY KEY, checksum CHAR(64), dirty BOOLEAN)")
			dbExec(t, db, "INSERT INTO schema_migrations VALUES (?, ?, FALSE)", name, fmt.Sprintf("%x", sha256.Sum256(source)))
		}
		owner, version, task, event := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		dbExec(t, db, "INSERT INTO users(id,account,password_hash) VALUES (?, 'legacy', 'fixture')", owner)
		video := addVideo(t, db, owner)
		dbExec(t, db, "INSERT INTO video_versions(id,video_id,revision,content_sha256,processing_config) VALUES (?,?,1,?,'{}')",
			version, video, strings.Repeat("0", 64))
		dbExec(t, db, "INSERT INTO processing_tasks(id,owner_id,version_id,stage,config_sha256) VALUES (?,?,?,'ingest_prepare',?)",
			task, owner, version, strings.Repeat("0", 64))
		dbExec(t, db, "INSERT INTO outbox_events(id,event_type,aggregate_id,payload) VALUES (?,'ingest.requested',?,'{}')", event, task)
		if err := migrations.Apply(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		if delivery := loadDelivery(t, db, task); delivery.EventID != event {
			t.Fatal("migration changed the pending delivery identity")
		}
	})
}

func TestAuthenticationAndCollectionRequests(t *testing.T) {
	db := testDatabase(t)
	if err := migrations.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	// Each concurrent request gets its own recorder. Discard logs in the concurrent case.
	handler := testHandler(t, db, io.Discard, nil)
	accountA := map[string]string{"account": "visitor-a", "password": strings.Repeat("练习密码", 24)}
	accountB := map[string]string{"account": "visitor-b", "password": "a different valid password"}
	userA, tokenA := registerAndLogin(t, handler, accountA)
	userB, tokenB := registerAndLogin(t, handler, accountB)
	wantStatus(t, request(handler, "POST", "/api/v1/auth/register", "", "", accountA), 409)
	wantStatus(t, request(handler, "POST", "/api/v1/auth/login", "", "",
		map[string]string{"account": accountA["account"], "password": strings.Repeat("练习密码", 23) + "最后不同"}), 401)
	wantStatus(t, request(handler, "GET", collectionsURL, tokenA+"tampered", "", nil), 401)
	var passwordHash string
	if err := db.QueryRow("SELECT password_hash FROM users WHERE id = ?", userA.ID).Scan(&passwordHash); err != nil ||
		passwordHash == accountA["password"] || !strings.HasPrefix(passwordHash, "$2a$") {
		t.Fatal("only the password hash should be stored")
	}

	const attempts = 4
	responses := make(chan *httptest.ResponseRecorder, attempts)
	for range attempts {
		go func() {
			responses <- request(handler, "POST", collectionsURL, tokenA, "same-key", map[string]string{"title": "  访谈  "})
		}()
	}
	var first collections.Collection
	for range attempts {
		reply := <-responses
		wantStatus(t, reply, 201)
		item := readResponse[collections.Collection](t, reply)
		if first.ID == "" {
			first = item
		}
		if item != first || item.Title != "访谈" || item.Revision != 1 {
			t.Fatalf("duplicate request did not return the same collection: %+v", item)
		}
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM collections WHERE owner_id = ?", userA.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("only one collection should have been inserted, got %d, %v", count, err)
	}
	reply := request(handler, "POST", collectionsURL, tokenA, "same-key", map[string]string{"title": "different"})
	wantStatus(t, reply, 409)
	wantCode(t, reply, "IDEMPOTENCY_CONFLICT")
	wantStatus(t, request(handler, "POST", collectionsURL, tokenA, "second", map[string]string{"title": "second"}), 201)
	wantStatus(t, request(handler, "POST", collectionsURL, tokenB, "same-key", map[string]string{"title": "other account"}), 201)

	url := collectionsURL + "/" + first.ID
	wantStatus(t, request(handler, "GET", url, tokenB, "", nil), 404)
	wantStatus(t, request(handler, "PATCH", url, tokenB, "", map[string]any{"title": "private", "revision": 1}), 404)
	wantStatus(t, request(handler, "GET", url+"/items", tokenB, "", nil), 404)
	rename := map[string]any{"title": "访谈合集", "revision": first.Revision}
	reply = request(handler, "PATCH", url, tokenA, "", rename)
	wantStatus(t, reply, 200)
	wantCode(t, request(handler, "PATCH", url, tokenA, "", rename), "REVISION_CONFLICT")
	replay := request(handler, "POST", collectionsURL, tokenA, "same-key", map[string]string{"title": first.Title})
	wantStatus(t, replay, 201)
	if current := readResponse[collections.Collection](t, replay); current.ID != first.ID || current.Title != "访谈合集" {
		t.Fatal("replay did not return the current collection at the original ID")
	}
	page := readResponse[collections.Page[collections.Collection]](t, request(handler, "GET", collectionsURL+"?limit=1", tokenA, "", nil))
	if len(page.Items) != 1 || page.NextCursor == nil {
		t.Fatal("expected a cursor after the first collection")
	}
	wantStatus(t, request(handler, "GET", collectionsURL+"?cursor="+*page.NextCursor, tokenB, "", nil), 400)
	secondPage := readResponse[collections.Page[collections.Collection]](t,
		request(handler, "GET", collectionsURL+"?cursor="+*page.NextCursor, tokenA, "", nil))
	if len(secondPage.Items) != 1 || secondPage.Items[0].ID == page.Items[0].ID {
		t.Fatal("collection pagination returned overlapping results")
	}

	videoA := addVideo(t, db, userA.ID)
	videoB := addVideo(t, db, userA.ID)
	videoC := addVideo(t, db, userA.ID)
	foreign := addVideo(t, db, userB.ID)
	itemURL := url + "/items/"
	wantStatus(t, request(handler, "PUT", itemURL+foreign, tokenA, "", nil), 404)
	wantStatus(t, request(handler, "PUT", itemURL+videoA, tokenB, "", nil), 404)
	wantStatus(t, request(handler, "PUT", itemURL+videoA, tokenA, "", nil), 200)
	// Simulate a position already reserved for a pending batch.
	dbExec(t, db, "UPDATE collections SET next_position = 3 WHERE id = ?", first.ID)
	wantStatus(t, request(handler, "PUT", itemURL+videoB, tokenA, "", nil), 200)
	added := request(handler, "PUT", itemURL+videoC, tokenA, "", nil)
	wantStatus(t, added, 200)
	revision := readResponse[collections.Collection](t, added).Revision
	if repeated := readResponse[collections.Collection](t, request(handler, "PUT", itemURL+videoC, tokenA, "", nil)); repeated.Revision != revision {
		t.Fatal("repeating PUT should not increment the revision")
	}
	memberPage := readResponse[collections.Page[collections.Member]](t, request(handler, "GET", url+"/items?limit=1", tokenA, "", nil))
	if memberPage.NextCursor == nil {
		t.Fatal("expected a cursor after the first member")
	}
	move := map[string]any{"video_id": videoC, "before_video_id": videoA, "revision": revision}
	reply = request(handler, "PATCH", url+"/items/order", tokenA, "", move)
	wantStatus(t, reply, 200)
	wantCode(t, request(handler, "PATCH", url+"/items/order", tokenA, "", move), "REVISION_CONFLICT")
	wantCode(t, request(handler, "GET", url+"/items?cursor="+*memberPage.NextCursor, tokenA, "", nil), "REVISION_CONFLICT")
	assertMembers(t, handler, tokenA, url, []collections.Member{
		{VideoID: videoC, Position: 1}, {VideoID: videoA, Position: 3}, {VideoID: videoB, Position: 4},
	})
	current := readResponse[collections.Collection](t, reply)
	move = map[string]any{"video_id": videoC, "before_video_id": nil, "revision": current.Revision}
	reply = request(handler, "PATCH", url+"/items/order", tokenA, "", move)
	wantStatus(t, reply, 200)
	assertMembers(t, handler, tokenA, url, []collections.Member{
		{VideoID: videoA, Position: 1}, {VideoID: videoB, Position: 3}, {VideoID: videoC, Position: 4},
	})
	wantStatus(t, request(handler, "DELETE", itemURL+videoC, tokenA, "", nil), 204)
	if err := db.QueryRow("SELECT COUNT(*) FROM videos WHERE id = ? AND deleted_at IS NULL", videoC).Scan(&count); err != nil || count != 1 {
		t.Fatalf("removing a member must preserve the video, count %d, %v", count, err)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", videoB)
	assertMembers(t, handler, tokenA, url, []collections.Member{{VideoID: videoA, Position: 1}})

	logHandler := testHandler(t, db, &logs, nil)
	wantStatus(t, request(logHandler, "GET", url, tokenA, "", nil), 200)
	wantStatus(t, request(logHandler, "POST", "/api/v1/auth/login", "", "", accountA), 200)
	if strings.Contains(logs.String(), accountA["password"]) || strings.Contains(logs.String(), tokenA) {
		t.Fatal("request logs contain authentication material")
	}
	dbExec(t, db, "UPDATE users SET status = 'disabled' WHERE id = ?", userA.ID)
	wantStatus(t, request(handler, "GET", url, tokenA, "", nil), 401)
}

func testDatabase(t *testing.T) *sql.DB {
	t.Helper()
	port := os.Getenv("API_TEST_MYSQL_PORT")
	if port == "" {
		t.Skip("set API_TEST_MYSQL_PORT to use an isolated MySQL test instance")
	}
	cfg := mysql.NewConfig()
	cfg.User = os.Getenv("API_TEST_MYSQL_USER")
	if cfg.User == "" {
		cfg.User = "root"
	}
	cfg.Passwd = os.Getenv("API_TEST_MYSQL_PASSWORD")
	cfg.Net, cfg.Addr = "tcp", "127.0.0.1:"+port
	cfg.Timeout, cfg.ReadTimeout = 3*time.Second, 15*time.Second
	cfg.ParseTime, cfg.MultiStatements = true, true
	// 队列按 UTC 判断到期时间，测试连接也按 UTC 写入列的默认时间。
	cfg.Params = map[string]string{"time_zone": "'+00:00'"}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg.DBName = "api_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	dbExec(t, db, "CREATE DATABASE "+cfg.DBName+" CHARACTER SET utf8mb4")
	t.Cleanup(func() { dbExec(t, db, "DROP DATABASE "+cfg.DBName) })
	schema, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = schema.Close() })
	return schema
}

func testHandler(t *testing.T, sqlDB *sql.DB, output io.Writer, files *storage.Local) http.Handler {
	t.Helper()
	return testHandlerWithPlanner(t, sqlDB, output, files, nil)
}

func testHandlerWithPlanner(t *testing.T, sqlDB *sql.DB, output io.Writer, files *storage.Local, client *summary.Client) http.Handler {
	t.Helper()
	return testHandlerWithModels(t, sqlDB, output, files, client, nil)
}

func testHandlerWithModels(t *testing.T, sqlDB *sql.DB, output io.Writer, files *storage.Local, client *summary.Client, visual *vision.Client) http.Handler {
	t.Helper()
	return testHandlerWithServices(t, sqlDB, output, files, client, visual, config.AgentToolsConfig{})
}

func testHandlerWithServices(t *testing.T, sqlDB *sql.DB, output io.Writer, files *storage.Local, client *summary.Client, visual *vision.Client,
	agentTools config.AgentToolsConfig, downloaders ...ingest.LinkDownloader,
) http.Handler {
	t.Helper()
	return testHandlerWithServicesAndLimiter(t, sqlDB, output, files, client, visual, agentTools, nil, downloaders...)
}

func testHandlerWithLimiter(t *testing.T, sqlDB *sql.DB, output io.Writer, files *storage.Local, limiter auth.Limiter) http.Handler {
	t.Helper()
	return testHandlerWithServicesAndLimiter(t, sqlDB, output, files, nil, nil, config.AgentToolsConfig{}, limiter)
}

func testHandlerWithServicesAndLimiter(t *testing.T, sqlDB *sql.DB, output io.Writer, files *storage.Local, client *summary.Client, visual *vision.Client,
	agentTools config.AgentToolsConfig, limiter auth.Limiter, downloaders ...ingest.LinkDownloader,
) http.Handler {
	t.Helper()
	db := testGORM(t, sqlDB)
	key := []byte("fixture-signing-key-for-collection-tests")
	authService, err := auth.NewService(auth.NewRepository(db), key)
	if err != nil {
		t.Fatal(err)
	}
	if limiter != nil {
		authService.WithLimiter(limiter)
	}
	var importService *ingest.Service
	if files != nil {
		var downloader ingest.LinkDownloader
		if len(downloaders) > 0 {
			downloader = downloaders[0]
		}
		importService = ingest.NewService(ingest.NewRepository(db).WithSummaryPlanner(client), files, ingest.Config{
			PublicURL: "http://127.0.0.1:8080", SigningKey: key, ProbeBinary: "ffprobe", VisionClient: visual,
			MaxBytes: 524288000, MaxDurationMS: 1800000, LinkDownloader: downloader,
		})
	}
	return New(authService, collections.NewService(collections.NewRepository(db), key), importService, conversations.NewRepository(db),
		notes.New(db, client, chatQuota(sqlDB, 12)),
		tasks.NewRepository(db), sqlDB.PingContext,
		slog.New(slog.NewJSONHandler(output, nil)), agentTools)
}

func testGORM(t *testing.T, sqlDB *sql.DB) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: sqlDB}), &gorm.Config{
		Logger: gormlog.Default.LogMode(gormlog.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func request(handler http.Handler, method, path, token, key string, data any) *httptest.ResponseRecorder {
	body, _ := json.Marshal(data)
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func wantStatus(t *testing.T, reply *httptest.ResponseRecorder, status int) {
	t.Helper()
	if reply.Code != status {
		t.Fatalf("status %d, want %d: %s", reply.Code, status, reply.Body)
	}
}

func wantCode(t *testing.T, reply *httptest.ResponseRecorder, code string) {
	t.Helper()
	data := readResponse[struct {
		RequestID string                `json:"request_id"`
		Error     struct{ Code string } `json:"error"`
	}](t, reply)
	if data.Error.Code != code || data.RequestID == "" || data.RequestID != reply.Header().Get("X-Request-ID") {
		t.Fatalf("want %q and a request ID, got %s", code, reply.Body)
	}
}

func readResponse[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var output T
	if err := json.Unmarshal(response.Body.Bytes(), &output); err != nil {
		t.Fatalf("invalid JSON response: %s: %v", response.Body, err)
	}
	return output
}

func dbExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func registerAndLogin(t *testing.T, handler http.Handler, input map[string]string) (auth.User, string) {
	t.Helper()
	reply := request(handler, "POST", "/api/v1/auth/register", "", "", input)
	wantStatus(t, reply, 201)
	user := readResponse[auth.User](t, reply)
	reply = request(handler, "POST", "/api/v1/auth/login", "", "", input)
	wantStatus(t, reply, 200)
	token := readResponse[auth.Token](t, reply)
	if token.TokenType != "Bearer" || token.AccessToken == "" || token.ExpiresIn != 1800 || reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid token response")
	}
	return user, token.AccessToken
}

func addVideo(t *testing.T, db *sql.DB, owner string) string {
	t.Helper()
	id := uuid.NewString()
	dbExec(t, db, "INSERT INTO videos (id, owner_id, title, source_kind, original_object_key) VALUES (?, ?, 'fixture', 'subtitle', 'fixture.srt')", id, owner)
	return id
}

func assertMembers(t *testing.T, handler http.Handler, token, url string, want []collections.Member) {
	t.Helper()
	reply := request(handler, "GET", url+"/items", token, "", nil)
	wantStatus(t, reply, 200)
	page := readResponse[collections.Page[collections.Member]](t, reply)
	if len(page.Items) != len(want) {
		t.Fatalf("members %+v, want %+v", page.Items, want)
	}
	for i, item := range page.Items {
		if item != want[i] {
			t.Fatalf("members %+v, want %+v", page.Items, want)
		}
	}
}
