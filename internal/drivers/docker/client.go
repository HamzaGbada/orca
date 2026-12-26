// Package docker implements engine.Engine, and remover.Remover, on top of
// the Docker Engine API.
//
// This is the only package in Orca that imports the Moby SDK. It issues
// read-only API calls (ping, info, version, list, inspect, disk usage,
// events), except in remove.go: the four single-resource removals of
// remover.Remover (ADR 0002).
package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/cli/cli/connhelper"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

// DefaultHost is the local Docker daemon Unix socket.
const DefaultHost = "unix:///var/run/docker.sock"

// Client is a Docker Engine API client: read-only, but for the removals in
// remove.go.
type Client struct {
	api  *client.Client
	host string
}

var _ engine.Engine = (*Client)(nil)

// Target selects a Docker daemon.
type Target struct {
	// URL is unix://, tcp:// or ssh://[user@]host[:port]. Empty uses
	// DOCKER_HOST when set, otherwise DefaultHost.
	URL string
	// TLSCertPath is a directory with ca.pem, cert.pem and key.pem for a
	// TLS-protected tcp:// daemon. Empty keeps DOCKER_CERT_PATH behaviour.
	TLSCertPath string
}

// Connect creates a client and verifies the daemon is reachable within
// timeout, negotiating the API version with the daemon. Failure to reach the
// daemon is reported as a wrapped engine.ErrUnavailable.
//
// ssh:// targets run `ssh [-l user] [-p port] -- host docker system
// dial-stdio`, like the docker CLI: the remote daemon needs no open port,
// and authentication is whatever the user's ssh setup provides.
func Connect(ctx context.Context, t Target, timeout time.Duration) (*Client, error) {
	url := t.URL
	if url == "" {
		url = os.Getenv(client.EnvOverrideHost)
	}

	var opts []client.Opt
	display := url
	if strings.HasPrefix(url, "ssh://") {
		helper, err := connhelper.GetConnectionHelper(url)
		if err != nil {
			return nil, fmt.Errorf("invalid ssh host %s: %w", url, err)
		}
		opts = []client.Opt{
			client.WithAPIVersionFromEnv(),
			client.WithHost(helper.Host),
			client.WithDialContext(helper.Dialer),
			client.WithAPIVersionNegotiation(),
		}
	} else {
		opts = []client.Opt{client.FromEnv, client.WithAPIVersionNegotiation()}
		if t.URL != "" {
			opts = append(opts, client.WithHost(t.URL))
		}
		if t.TLSCertPath != "" {
			opts = append(opts, client.WithTLSClientConfig(
				filepath.Join(t.TLSCertPath, "ca.pem"),
				filepath.Join(t.TLSCertPath, "cert.pem"),
				filepath.Join(t.TLSCertPath, "key.pem")))
		}
	}

	api, err := client.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("initialize docker client: %w", err)
	}
	if display == "" {
		display = api.DaemonHost()
	}

	pingCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if _, err := api.Ping(pingCtx, client.PingOptions{NegotiateAPIVersion: true}); err != nil {
		api.Close()
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		if errors.Is(pingCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: no response from %s within %s", engine.ErrUnavailable, display, timeout)
		}
		return nil, fmt.Errorf("%w: %s: %v", engine.ErrUnavailable, display, err)
	}

	return &Client{api: api, host: display}, nil
}

func (c *Client) Close() error {
	return c.api.Close()
}

func (c *Client) Info(ctx context.Context) (engine.DaemonInfo, error) {
	res, err := c.api.Info(ctx, client.InfoOptions{})
	if err != nil {
		return engine.DaemonInfo{}, fmt.Errorf("docker info: %w", err)
	}
	ver, err := c.api.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return engine.DaemonInfo{}, fmt.Errorf("docker version: %w", err)
	}

	i := res.Info
	return engine.DaemonInfo{
		ID:            i.ID,
		Host:          c.host,
		ServerVersion: i.ServerVersion,
		APIVersion:    c.api.ClientVersion(),
		MaxAPIVersion: ver.APIVersion,
		OS:            i.OperatingSystem,
		OSType:        i.OSType,
		Architecture:  i.Architecture,
		KernelVersion: i.KernelVersion,
		CPUs:          i.NCPU,
		MemoryBytes:   i.MemTotal,
		StorageDriver: i.Driver,
		DriverStatus:  i.DriverStatus,
		DataRoot:      i.DockerRootDir,
		LoggingDriver: i.LoggingDriver,
		Containers:    i.Containers,
		Running:       i.ContainersRunning,
		Paused:        i.ContainersPaused,
		Stopped:       i.ContainersStopped,
		Images:        i.Images,
		SystemTime:    parseTime(i.SystemTime),
	}, nil
}

func unix(t time.Time) string { return fmt.Sprintf("%d.%09d", t.Unix(), t.Nanosecond()) }

func event(m events.Message) engine.Event {
	t := time.Unix(0, m.TimeNano)
	if m.TimeNano == 0 {
		t = time.Unix(m.Time, 0)
	}
	return engine.Event{Type: string(m.Type), Action: string(m.Action), ActorID: m.Actor.ID, Time: t, Attributes: m.Actor.Attributes}
}

func (c *Client) WatchEvents(ctx context.Context, since time.Time, handle func(engine.Event)) error {
	var opts client.EventsListOptions
	if !since.IsZero() {
		opts.Since = unix(since)
	}
	res := c.api.Events(ctx, opts)
	for {
		select {
		case m := <-res.Messages:
			handle(event(m))
		case err := <-res.Err:
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("docker events: %w", err)
		case <-ctx.Done():
			return nil
		}
	}
}

func (c *Client) Events(ctx context.Context, since, until time.Time) ([]engine.Event, error) {
	res := c.api.Events(ctx, client.EventsListOptions{Since: unix(since), Until: unix(until)})
	var out []engine.Event
	for {
		select {
		case m := <-res.Messages:
			out = append(out, event(m))
		case err := <-res.Err:
			if errors.Is(err, io.EOF) { // the daemon closes the stream at until
				return out, nil
			}
			return nil, fmt.Errorf("docker events: %w", err)
		}
	}
}

func (c *Client) DiskUsage(ctx context.Context) (engine.DiskUsage, error) {
	// Volumes are skipped: sizing them walks every volume and is not needed
	// for image/layer accounting.
	res, err := c.api.DiskUsage(ctx, client.DiskUsageOptions{
		Containers: true,
		Images:     true,
		BuildCache: true,
	})
	if err != nil {
		return engine.DiskUsage{}, fmt.Errorf("docker system df: %w", err)
	}
	return engine.DiskUsage{
		ImagesSize:     res.Images.TotalSize,
		ContainersSize: res.Containers.TotalSize,
		BuildCacheSize: res.BuildCache.TotalSize,
	}, nil
}

func (c *Client) ImagesSize(ctx context.Context) (int64, error) {
	res, err := c.api.DiskUsage(ctx, client.DiskUsageOptions{Images: true})
	if err != nil {
		return 0, fmt.Errorf("image disk usage: %w", err)
	}
	return res.Images.TotalSize, nil
}

// notFound marks Docker "no such object" errors with engine.ErrNotFound.
func notFound(err error) error {
	if cerrdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %v", engine.ErrNotFound, err)
	}
	return err
}

// parseTime parses an RFC 3339 timestamp. Docker reports "never" as
// "0001-01-01T00:00:00Z", which parses to the zero time; malformed values
// are also left zero.
func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}
