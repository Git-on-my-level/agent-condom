package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/api"
	"github.com/Git-on-my-level/agent-condom/internal/config"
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
	token, err := config.ReadTokenFile(*tokenFile)
	if err != nil {
		return 1, fmt.Errorf("worker token: %w", err)
	}
	client, err := c.client()
	if err != nil {
		return 1, err
	}
	handler, err := mcp.NewHTTPHandler(client, c.Version, token, *origin)
	if err != nil {
		return 2, err
	}
	listener, err := api.ListenLocal(*listen)
	if err != nil {
		return 1, err
	}
	return 0, api.ServeHTTP(ctx, listener, &http.Server{Handler: handler, WriteTimeout: 65 * time.Second})
}
