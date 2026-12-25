// Package testcollector takes the telemetry of tests as an OpenTelemetry collector does.
package testcollector

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	collector "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/grpc"
	_ "google.golang.org/grpc/encoding/gzip" // Clients may compress.
	"google.golang.org/protobuf/proto"
)

// Record is an event in the JSON form of its specification, with numbers as int64.
//
// https://github.com/ethDreamer/pq-measurement-spec/blob/main/spec/common.md#wire-representation
type Record map[string]any

// Collector keeps what it is sent.
type Collector struct {
	collector.UnimplementedLogsServiceServer

	// Answer, if set, decides on each request. A request with an error is not kept.
	Answer func(*collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error)

	mu      sync.Mutex
	records []Record
}

// GRPC returns the URL at which it takes requests over gRPC, until the test ends.
func (c *Collector) GRPC(t testing.TB) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	collector.RegisterLogsServiceServer(server, c)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return "http://" + listener.Addr().String()
}

// HTTP returns the URL at which it takes requests over HTTP, until the test ends.
func (c *Collector) HTTP(t testing.TB) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			unzipped, err := gzip.NewReader(body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body = unzipped
		}
		data, err := io.ReadAll(body)
		request := new(collector.ExportLogsServiceRequest)
		if err == nil {
			err = proto.Unmarshal(data, request)
		}
		if err != nil || r.URL.Path != "/v1/logs" {
			http.Error(w, fmt.Sprint(err), http.StatusBadRequest)
			return
		}
		response, err := c.Export(r.Context(), request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		encoded, _ := proto.Marshal(response)
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(encoded)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// Export takes a request.
func (c *Collector) Export(_ context.Context, request *collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	response := &collector.ExportLogsServiceResponse{}
	if c.Answer != nil {
		var err error
		if response, err = c.Answer(request); err != nil {
			return nil, err
		}
	}
	for _, resource := range request.ResourceLogs {
		of := attributes(resource.Resource.Attributes)
		for _, scope := range resource.ScopeLogs {
			for _, log := range scope.LogRecords {
				record := Record{
					"event_name": log.EventName, "timestamp_unix_ns": strconv.FormatUint(log.TimeUnixNano, 10),
					"node_id": of["eth.node.id"], "service_name": of["service.name"], "process_id": of["service.instance.id"],
				}
				data := map[string]any{}
				prefix := log.EventName[:strings.LastIndexByte(log.EventName, '.')+1]
				for name, value := range attributes(log.Attributes) {
					if field, ok := strings.CutPrefix(name, "eth.telemetry."); ok {
						record[field] = value
					} else if field, ok := strings.CutPrefix(name, prefix); ok {
						data[field] = value
					} else {
						record[name] = value
					}
				}
				record["data"] = data
				c.records = append(c.records, record)
			}
		}
	}
	return response, nil
}

// Records returns the records of an event so far, or all if event is empty.
func (c *Collector) Records(event string) []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	var found []Record
	for _, record := range c.records {
		if event == "" || record["event_name"] == event {
			found = append(found, record)
		}
	}
	return found
}

// Save writes the records to a file of the directory that TELEMETRY_RECORDS names, if it does, for the
// specification's tools to check.
func (c *Collector) Save(t testing.TB) {
	t.Helper()
	dir := os.Getenv("TELEMETRY_RECORDS")
	if dir == "" {
		return
	}
	encoded, err := json.Marshal(c.Records(""))
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, t.Name()+".json"), encoded, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// At returns the value at a path of names like data.object.slot, or nil.
func (r Record) At(path string) any {
	var value any = map[string]any(r)
	for name := range strings.SplitSeq(path, ".") {
		fields, _ := value.(map[string]any)
		value = fields[name]
	}
	return value
}

func attributes(list []*common.KeyValue) map[string]any {
	found := map[string]any{}
	for _, one := range list {
		found[one.Key] = plain(one.Value)
	}
	return found
}

func plain(value *common.AnyValue) any {
	switch v := value.GetValue().(type) {
	case *common.AnyValue_StringValue:
		return v.StringValue
	case *common.AnyValue_IntValue:
		return v.IntValue
	case *common.AnyValue_BoolValue:
		return v.BoolValue
	case *common.AnyValue_KvlistValue:
		return attributes(v.KvlistValue.Values)
	case *common.AnyValue_ArrayValue:
		list := []any{}
		for _, one := range v.ArrayValue.Values {
			list = append(list, plain(one))
		}
		return list
	}
	return nil
}
