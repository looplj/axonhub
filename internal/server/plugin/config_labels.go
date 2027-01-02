// 职责: 读取插件 KV 中与当前配置版本匹配的密钥列表显示标签。
// 关联文件:
//   internal/objects/plugin.go
//   internal/server/plugin/config_mask.go
//   internal/server/plugin/kv.go
//   internal/server/plugin/invoke.go
//   internal/server/gql/plugin.resolvers.go
// 注意事项:
//   只有配置版本和列表长度都匹配时才显示标签。

package plugin

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const maxConfigLabelBytes = 256

// ConfigLabel associates display text with an opaque secret reference for one field.
type ConfigLabel struct {
	Field     string
	Reference string
	Label     string
}

type configLabelSet struct {
	ConfigRevision string   `json:"configRevision"`
	Labels         []string `json:"labels"`
}

func (m *Manager) ConfigLabels(ctx context.Context, id int) ([]ConfigLabel, error) {
	row, err := m.oneRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	labels := []ConfigLabel{}
	schema := row.Manifest.ConfigSchema
	if schema == nil || row.ConfigRevision == "" {
		return labels, nil
	}

	prefix := secretListReferencePrefix(row.ConfigRevision)
	for _, field := range slices.Sorted(maps.Keys(schema.Properties)) {
		prop := schema.Properties[field]
		if !prop.IsSecretList() || prop.LabelsFromKV == "" {
			continue
		}
		items, ok := secretList(row.Config[field])
		if !ok || len(items) == 0 {
			continue
		}
		entry, err := m.KVGet(ctx, row.PluginID, row.ID, kvDefaultNamespace, prop.LabelsFromKV)
		if err != nil {
			return nil, err
		}
		if entry == nil {
			continue
		}
		var set configLabelSet
		if err := json.Unmarshal([]byte(entry.Value), &set); err != nil || set.ConfigRevision != row.ConfigRevision || len(set.Labels) != len(items) {
			continue
		}
		for i, raw := range set.Labels {
			label := strings.TrimSpace(raw)
			if label == "" || len(label) > maxConfigLabelBytes || (items[i] != "" && strings.Contains(label, items[i])) {
				continue
			}
			labels = append(labels, ConfigLabel{Field: field, Reference: prefix + strconv.Itoa(i), Label: label})
		}
	}
	return labels, nil
}
