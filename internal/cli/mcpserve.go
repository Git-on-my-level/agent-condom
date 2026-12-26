package cli

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/mcp"
)

func (c *command) mcpServe(ctx context.Context, args []string) (int, error) {
	flags := c.flags("mcp serve")
	listen := flags.String("listen", "127.0.0.1:7466", "loopback listener behind the HTTPS proxy")
	origin := flags.String("origin", "", "external HTTPS origin, for example https://acdm.example.com")
	tokenFile := flags.String("token-file", "", "private file containing the worker bearer token")
	if err := c.parse(flags, args, 0, 0); err != nil {
		return 2, err
	}
	if *tokenFile == "" || *origin == "" {
		return 2, errors.New("--origin and --token-file are required")
	}
	host, port, err := net.SplitHostPort(*listen)
	if _, portErr := strconv.ParseUint(port, 10, 16); err != nil || host != "127.0.0.1" || portErr != nil {
		return 2, errors.New("--listen must be 127.0.0.1:PORT; publish the gateway through a same-host HTTPS proxy")
	}
	// Check before opening so a FIFO or device path cannot block indefinitely.
	preInfo, err := os.Stat(*tokenFile)
	if err != nil {
		return 1, err
	}
	if !preInfo.Mode().IsRegular() || preInfo.Mode().Perm()&0077 != 0 || preInfo.Size() > 4096 {
		return 1, errors.New("worker token must be a private regular file (mode 0600 or stricter, at most 4096 bytes)")
	}
	file, err := os.Open(*tokenFile)
	if err != nil {
		return 1, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 1, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return 1, errors.New("worker token must be a private regular file (mode 0600 or stricter, at most 4096 bytes)")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return 1, err
	}
	if len(data) > 4096 {
		return 1, errors.New("worker token file exceeds 4096 bytes")
	}
	client, err := c.client()
	if err != nil {
		return 1, err
	}
	handler, err := mcp.NewHTTPHandler(client, c.Version, strings.TrimSpace(string(data)), *origin)
	if err != nil {
		return 2, err
	}
	listener, err := api.ListenLocal(*listen)
	if err != nil {
		return 1, err
	}
	return 0, api.ServeHTTP(ctx, listener, &http.Server{Handler: handler, WriteTimeout: 65 * time.Second})
}
