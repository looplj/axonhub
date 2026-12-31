// 职责: 把执行记录的 error_message 截断到数据库列宽，避免超长错误说明拖垮整条状态更新。
// 关联文件:
//   internal/ent/schema/request_execution.go
//   internal/server/biz/request.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   request_executions.error_message 是 field.String，在 MySQL/MariaDB 上为 varchar(255)，严格模式下超长会返回 Error 1406。
//   按字符（rune）而不是字节截断，MySQL 的 varchar 长度以字符计。

package biz

import "unicode/utf8"

const (
	executionErrorMessageMaxRunes = 255
	executionErrorMessageEllipsis = "…"
)

// truncateExecutionErrorMessage limits msg to executionErrorMessageMaxRunes
// characters, ending with an ellipsis when it was shortened.
func truncateExecutionErrorMessage(msg string) string {
	if utf8.RuneCountInString(msg) <= executionErrorMessageMaxRunes {
		return msg
	}

	keep := executionErrorMessageMaxRunes - utf8.RuneCountInString(executionErrorMessageEllipsis)
	runes := []rune(msg)

	return string(runes[:keep]) + executionErrorMessageEllipsis
}
