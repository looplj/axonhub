// 职责: 在等待上游首个输出之前周期性向下游发送 SSE 心跳，避免长首字等待期间无字节可发。
// 关联文件:
//
//	internal/server/api/chat.go
//	internal/server/api/sse_encoder.go
//	internal/server/config.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	一旦写出第一个心跳，SSE 响应头已经发出，后续错误只能通过 SSE error 事件返回。
package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
)

// preStreamHeartbeat sends SSE heartbeats while the handler waits for the
// orchestrator to hand over the upstream stream. Nothing is written when the
// stream becomes ready before the first interval elapses.
type preStreamHeartbeat struct {
	c         *gin.Context
	format    sseHeartbeatFormat
	stop      chan struct{}
	done      chan struct{}
	once      sync.Once
	committed atomic.Bool
	wrote     atomic.Bool
}

func startPreStreamHeartbeat(ctx context.Context, c *gin.Context, interval time.Duration, format sseHeartbeatFormat) *preStreamHeartbeat {
	heartbeat := &preStreamHeartbeat{
		c:      c,
		format: format,
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error(ctx, "SSE pre-stream heartbeat panic", log.Any("panic", r))
			}

			close(heartbeat.done)
		}()

		timer := time.NewTimer(interval)
		defer timer.Stop()

		count := 0
		for {
			select {
			case <-heartbeat.stop:
				return
			case <-ctx.Done():
				return
			case <-timer.C:
				if err := heartbeat.send(ctx); err != nil {
					if ctx.Err() == nil {
						log.Warn(ctx, "Failed to write SSE pre-stream heartbeat", log.Cause(err))
					}

					return
				}

				count++
				log.Info(ctx, "SSE heartbeat sent",
					log.Int("heartbeat_count", count),
					log.String("heartbeat_format", sseHeartbeatFormatName(format)),
					log.Duration("interval", interval),
					log.Bool("before_first_token", true),
				)
				timer.Reset(interval)
			}
		}
	}()

	return heartbeat
}

func (h *preStreamHeartbeat) send(ctx context.Context) error {
	if !h.committed.Load() {
		// The response headers are committed by the first flush, so the CORS
		// header stream responses normally carry has to be set before it.
		h.c.Header("Access-Control-Allow-Origin", "*")
		setSSEHeaders(h.c)
		if err := flushSSE(ctx, h.c.Writer); err != nil {
			return err
		}
		h.committed.Store(true)
	}

	if err := writeSSEHeartbeatEvent(ctx, h.c.Writer, h.format); err != nil {
		return err
	}

	h.wrote.Store(true)

	return nil
}

// Stop stops the heartbeat loop and waits for it to exit. It reports whether
// the response headers were committed, even if the first heartbeat event itself
// failed to write after the flush.
func (h *preStreamHeartbeat) Stop() bool {
	if h == nil {
		return false
	}

	h.once.Do(func() { close(h.stop) })
	<-h.done

	return h.committed.Load()
}
