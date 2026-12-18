package imapx

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

const idleRenewInterval = 20 * time.Minute

// WatchIdle opens a dedicated IMAP connection to watch INBOX via RFC 2177 IDLE
// and calls onEvent whenever new mail arrives (EXISTS count increases).
// It runs until ctx is cancelled, automatically reconnecting on drops.
func (c *Client) WatchIdle(ctx context.Context, onEvent func()) error {
	if !c.cfg.Idle {
		return nil
	}
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		supported, err := c.runIdleSession(ctx, onEvent)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !supported {
			return fmt.Errorf("imap server %s does not advertise IDLE capability", c.cfg.Host)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "imap idle: %v (reconnecting in %s)\n", err, backoff)
		} else {
			backoff = 2 * time.Second
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (c *Client) runIdleSession(ctx context.Context, onEvent func()) (supported bool, err error) {
	notify := make(chan struct{}, 1)
	opts := &imapclient.Options{
		UnilateralDataHandler: &imapclient.UnilateralDataHandler{
			Mailbox: func(data *imapclient.UnilateralDataMailbox) {
				if data != nil && data.NumMessages != nil {
					select {
					case notify <- struct{}{}:
					default:
					}
				}
			},
		},
	}

	ic, caps, err := dialRaw(ctx, c.cfg, opts)
	if err != nil {
		return true, err
	}
	defer func() {
		if ctx.Err() == nil {
			_ = ic.Logout().Wait()
		}
		_ = ic.Close()
	}()

	if !caps.Has(imap.CapIdle) && !caps.Has(imap.CapIMAP4rev2) {
		return false, nil
	}

	if _, err := ic.Select(c.cfg.Inbox, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return true, fmt.Errorf("select %s: %w", c.cfg.Inbox, err)
	}

	for {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		idleCmd, err := ic.Idle()
		if err != nil {
			return true, fmt.Errorf("start idle: %w", err)
		}

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- idleCmd.Wait()
		}()

		timer := time.NewTimer(idleRenewInterval)
		shouldNotify := false
		sessionErr := error(nil)

		select {
		case <-ctx.Done():
			timer.Stop()
			_ = idleCmd.Close()
			<-waitDone
			return true, ctx.Err()
		case <-notify:
			timer.Stop()
			shouldNotify = true
			if cerr := idleCmd.Close(); cerr != nil {
				sessionErr = cerr
			}
			if werr := <-waitDone; werr != nil && sessionErr == nil {
				sessionErr = werr
			}
		case <-timer.C:
			if cerr := idleCmd.Close(); cerr != nil {
				sessionErr = cerr
			}
			if werr := <-waitDone; werr != nil && sessionErr == nil {
				sessionErr = werr
			}
		case werr := <-waitDone:
			timer.Stop()
			sessionErr = werr
			if sessionErr == nil {
				sessionErr = fmt.Errorf("idle ended unexpectedly")
			}
		}

		if shouldNotify && onEvent != nil {
			onEvent()
		}
		if sessionErr != nil {
			return true, sessionErr
		}
	}
}
