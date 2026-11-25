// This command checks Asynq/Redis compatibility; it is not a business worker.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hibiken/asynq"
)

func main() {
	data, err := os.ReadFile("../.env")
	if err != nil {
		panic("local .env is required")
	}
	config := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(key, "#") {
			config[key] = value
		}
	}
	option := asynq.RedisClientOpt{Addr: "127.0.0.1:" + config["REDIS_PORT"], Password: config["REDIS_PASSWORD"]}
	queue := fmt.Sprintf("preparation-%d", time.Now().UnixNano())
	server := asynq.NewServer(option, asynq.Config{Concurrency: 1, Queues: map[string]int{queue: 1}, ShutdownTimeout: 5 * time.Second})
	done := make(chan bool, 1)
	mux := asynq.NewServeMux()
	mux.HandleFunc("preparation:probe", func(ctx context.Context, task *asynq.Task) error {
		if string(task.Payload()) != `{"synthetic":true}` {
			return fmt.Errorf("unexpected synthetic payload")
		}
		done <- true
		return nil
	})
	if err := server.Start(mux); err != nil {
		panic("Asynq server start failed")
	}
	client := asynq.NewClient(option)
	_, err = client.Enqueue(asynq.NewTask("preparation:probe", []byte(`{"synthetic":true}`)), asynq.Queue(queue), asynq.MaxRetry(0), asynq.Timeout(10*time.Second))
	if err != nil {
		server.Shutdown()
		panic("Asynq enqueue failed")
	}
	select {
	case <-done:
		fmt.Println("PASS: Go Asynq enqueue/process synthetic task")
	case <-time.After(25 * time.Second):
		server.Shutdown()
		panic("Asynq processing timed out")
	}
	server.Shutdown()
	_ = client.Close()
	inspector := asynq.NewInspector(option)
	if err := inspector.DeleteQueue(queue, false); err != nil {
		panic("temporary probe queue cleanup failed")
	}
	_ = inspector.Close()
}
