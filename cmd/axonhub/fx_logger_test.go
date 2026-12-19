// 职责: 验证 fx 启动失败时，实际错误会被写到 stderr。
// 关联文件:
//
//	cmd/axonhub/main.go
package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
)

func TestLoggerReportsStartupErrors(t *testing.T) {
	startErr := errors.New("boom")

	tests := []struct {
		name    string
		option  fx.Option
		wantErr bool
	}{
		{
			name: "constructor error",
			option: fx.Options(
				fx.Provide(func() (int, error) { return 0, startErr }),
				fx.Invoke(func(int) {}),
			),
			wantErr: true,
		},
		{
			name:    "invoke error",
			option:  fx.Invoke(func() error { return startErr }),
			wantErr: true,
		},
		{
			name: "OnStart error",
			option: fx.Invoke(func(lc fx.Lifecycle) {
				lc.Append(fx.StartHook(func() error { return startErr }))
			}),
			wantErr: true,
		},
		{
			name:   "successful start",
			option: fx.Options(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer

			app := fx.New(
				fx.WithLogger(func() fxevent.Logger { return &logger{stderr: &stderr} }),
				tt.option,
			)

			err := app.Start(context.Background())
			if !tt.wantErr {
				require.NoError(t, err)
				require.NoError(t, app.Stop(context.Background()))
				assert.Empty(t, stderr.String())

				return
			}

			require.ErrorIs(t, err, startErr)
			assert.Contains(t, stderr.String(), "failed to start server: ")
			assert.Contains(t, stderr.String(), "boom")
		})
	}
}
