package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	collector "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	gzipcodec "google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// call sends a request once and returns the collector's answer. The error is errRetry if the same request may
// succeed later.
//
// https://opentelemetry.io/docs/specs/otlp/
type call func(ctx context.Context, request *collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error)

var errRetry = errors.New("the collector is not available")

// dial returns the call to the collector, and what to close after the last one. It does not connect yet.
func dial(s *settings) (call, func(), error) {
	if s.http {
		transport := &http.Transport{TLSClientConfig: s.tls, ForceAttemptHTTP2: true}
		return s.overHTTP(&http.Client{Transport: transport}), transport.CloseIdleConnections, nil
	}
	security := insecure.NewCredentials()
	if s.tls != nil {
		security = credentials.NewTLS(s.tls)
	}
	connection, err := grpc.NewClient(s.endpoint.Host, grpc.WithTransportCredentials(security), grpc.WithDisableRetry())
	if err != nil {
		return nil, nil, err
	}
	return s.overGRPC(collector.NewLogsServiceClient(connection)), func() { _ = connection.Close() }, nil
}

func (s *settings) overGRPC(client collector.LogsServiceClient) call {
	var options []grpc.CallOption
	if s.gzip {
		options = append(options, grpc.UseCompressor(gzipcodec.Name))
	}
	headers := metadata.New(s.headers)
	return func(ctx context.Context, request *collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error) {
		ctx, cancel := context.WithTimeout(metadata.NewOutgoingContext(ctx, headers), s.timeout)
		defer cancel()
		response, err := client.Export(ctx, request, options...)
		switch status.Code(err) {
		case codes.Canceled, codes.DeadlineExceeded, codes.Aborted, codes.OutOfRange, codes.Unavailable, codes.DataLoss:
			return nil, fmt.Errorf("%w: %w", errRetry, err)
		}
		return response, err
	}
}

func (s *settings) overHTTP(client *http.Client) call {
	return func(ctx context.Context, message *collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error) {
		body, err := proto.Marshal(message)
		if err != nil {
			return nil, err
		}
		if s.gzip {
			var zipped bytes.Buffer
			w := gzip.NewWriter(&zipped)
			if _, err := w.Write(body); err != nil {
				return nil, err
			}
			if err := w.Close(); err != nil {
				return nil, err
			}
			body = zipped.Bytes()
		}
		ctx, cancel := context.WithTimeout(ctx, s.timeout)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint.String(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for name, value := range s.headers {
			request.Header.Set(name, value)
		}
		request.Header.Set("Content-Type", "application/x-protobuf")
		if s.gzip {
			request.Header.Set("Content-Encoding", "gzip")
		}
		answer, err := client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errRetry, err)
		}
		defer answer.Body.Close() //nolint:errcheck // It is only read.
		data, err := io.ReadAll(io.LimitReader(answer.Body, 1<<20))
		switch answer.StatusCode {
		case http.StatusOK:
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return nil, fmt.Errorf("%w: status %d", errRetry, answer.StatusCode)
		default:
			return nil, fmt.Errorf("the collector answered with status %d", answer.StatusCode)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errRetry, err)
		}
		response := new(collector.ExportLogsServiceResponse)
		return response, proto.Unmarshal(data, response)
	}
}
