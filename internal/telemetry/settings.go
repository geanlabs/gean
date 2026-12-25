package telemetry

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/geanlabs/gean/internal/core/logger"
)

// settings say where the records go, and whose they are.
//
// https://opentelemetry.io/docs/specs/otel/protocol/exporter/
type settings struct {
	// endpoint has a path only with HTTP.
	endpoint *url.URL
	http     bool
	gzip     bool
	headers  map[string]string
	timeout  time.Duration
	tls      *tls.Config

	service string
	// resource has the attributes of the process besides the service's name and instance.
	resource map[string]string
}

const nodeID = "eth.node.id"

// readSettings reads the standard variables. No error has the value of a header.
func readSettings(getenv func(string) string, service string) (*settings, error) {
	signal := func(name string) string {
		if value := getenv("OTEL_EXPORTER_OTLP_LOGS_" + name); value != "" {
			return value
		}
		return getenv("OTEL_EXPORTER_OTLP_" + name)
	}
	s := &settings{service: service, timeout: 10 * time.Second}
	if name := getenv("OTEL_SERVICE_NAME"); name != "" {
		s.service = name
	}

	var err error
	if s.resource, err = pairs(getenv("OTEL_RESOURCE_ATTRIBUTES")); err != nil {
		return nil, fmt.Errorf("OTEL_RESOURCE_ATTRIBUTES: %w", err)
	}
	if id := s.resource[nodeID]; id == "" || len(id) > 256 {
		return nil, errors.New("OTEL_RESOURCE_ATTRIBUTES has to name the node, like eth.node.id=gean-1")
	}
	for _, name := range []string{"service.name", "service.instance.id"} {
		if s.resource[name] != "" {
			logger.Warn(logger.Node, "%s in OTEL_RESOURCE_ATTRIBUTES is not used", name)
			delete(s.resource, name)
		}
	}
	if s.headers, err = pairs(signal("HEADERS")); err != nil {
		return nil, fmt.Errorf("OTLP headers: %w", err)
	}

	switch protocol := signal("PROTOCOL"); protocol {
	case "", "grpc":
	case "http/protobuf":
		s.http = true
	default:
		return nil, fmt.Errorf("OTLP protocol %q is not grpc or http/protobuf", protocol)
	}
	switch compression := signal("COMPRESSION"); compression {
	case "", "none":
	case "gzip":
		s.gzip = true
	default:
		return nil, fmt.Errorf("OTLP compression %q is not gzip or none", compression)
	}
	if text := signal("TIMEOUT"); text != "" {
		ms, err := strconv.ParseUint(text, 10, 31)
		if err != nil || ms == 0 {
			return nil, fmt.Errorf("OTLP timeout %q is not in milliseconds", text)
		}
		s.timeout = time.Duration(ms) * time.Millisecond //nolint:gosec // It has 31 bits.
	}
	if err := s.readEndpoint(getenv); err != nil {
		return nil, err
	}
	return s, s.readTLS(signal)
}

func (s *settings) readEndpoint(getenv func(string) string) error {
	text, path := getenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"), ""
	if text == "" {
		text, path = getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "/v1/logs"
	}
	if text == "" {
		text = "http://localhost:4317"
		if s.http {
			text = "http://localhost:4318"
		}
	}
	endpoint, err := url.Parse(text)
	if err != nil || endpoint.Host == "" || endpoint.Scheme != "http" && endpoint.Scheme != "https" {
		return errors.New("the OTLP endpoint is not a URL with http or https")
	}
	if s.http {
		s.endpoint = endpoint.JoinPath(path)
		return nil
	}
	if strings.Trim(endpoint.Path, "/") != "" {
		return errors.New("the OTLP endpoint has a path, which gRPC does not use")
	}
	if endpoint.Port() == "" {
		return errors.New("the OTLP endpoint has no port")
	}
	s.endpoint = endpoint
	return nil
}

func (s *settings) readTLS(signal func(string) string) error {
	authority, certificate, key := signal("CERTIFICATE"), signal("CLIENT_CERTIFICATE"), signal("CLIENT_KEY")
	if s.endpoint.Scheme == "http" {
		if authority != "" || certificate != "" || key != "" {
			return errors.New("OTLP certificates need an https endpoint")
		}
		return nil
	}
	s.tls = &tls.Config{MinVersion: tls.VersionTLS12}
	if authority != "" {
		pem, err := os.ReadFile(authority)
		if err != nil {
			return err
		}
		s.tls.RootCAs = x509.NewCertPool()
		if !s.tls.RootCAs.AppendCertsFromPEM(pem) {
			return fmt.Errorf("%s has no certificate", authority)
		}
	}
	if certificate != "" || key != "" {
		pair, err := tls.LoadX509KeyPair(certificate, key)
		if err != nil {
			return fmt.Errorf("OTLP client certificate: %w", err)
		}
		s.tls.Certificates = []tls.Certificate{pair}
	}
	return nil
}

// pairs reads a list like a=1,b=2, whose values may be percent-encoded.
func pairs(list string) (map[string]string, error) {
	found := map[string]string{}
	for item := range strings.SplitSeq(list, ",") {
		if strings.TrimSpace(item) == "" {
			continue
		}
		name, value, ok := strings.Cut(item, "=")
		name = strings.TrimSpace(name)
		value, err := url.PathUnescape(strings.TrimSpace(value))
		if !ok || name == "" || err != nil {
			return nil, errors.New("not a list like name=value,name=value")
		}
		found[name] = value
	}
	return found, nil
}
