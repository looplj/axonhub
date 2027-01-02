package plugin

import (
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/looplj/axonhub/internal/objects"
)

// SecretMask is the exact GraphQL value returned for a scalar secret config field.
// Posting this value back leaves the stored secret unchanged.
const SecretMask = "******"

const secretListRefPrefix = SecretMask + ":"

// maskConfig returns the config shown by GraphQL.
// Scalar secrets and list entries become SecretMask. A missing non-secret field receives its
// schema default. The stored map is not modified. A nil or empty schema
// declares no fields, so the result is an empty object.
func maskConfig(schema *objects.PluginConfigSchema, stored map[string]any) map[string]any {
	return presentConfig(schema, stored, "")
}

func editableConfig(schema *objects.PluginConfigSchema, stored map[string]any, revision string) map[string]any {
	return presentConfig(schema, stored, secretListReferencePrefix(revision))
}

func secretListReferencePrefix(revision string) string {
	return secretListRefPrefix + revision + ":"
}

func presentConfig(schema *objects.PluginConfigSchema, stored map[string]any, listRef string) map[string]any {
	out := map[string]any{}
	if schema == nil || len(schema.Properties) == 0 {
		return out
	}
	for name, prop := range schema.Properties {
		value, ok := storedValue(stored, name)
		if prop.IsSecret() {
			if ok {
				if prop.IsSecretList() {
					if items, valid := secretList(value); valid {
						masked := make([]string, len(items))
						for i := range masked {
							masked[i] = SecretMask
							if listRef != "" {
								masked[i] = listRef + strconv.Itoa(i)
							}
						}
						out[name] = masked
					}
				} else {
					out[name] = SecretMask
				}
			}
			continue
		}
		if ok {
			out[name] = value
			continue
		}
		if prop.Default != nil {
			out[name] = prop.Default
		}
	}
	return out
}

// keepSecretValues copies incoming and restores stored secrets when the
// incoming value is exactly SecretMask. A mask for a secret that was never
// stored is dropped, so the mask itself is not written. A nil incoming map
// stays nil and fails config validation.
func keepSecretValues(schema *objects.PluginConfigSchema, stored, incoming map[string]any) map[string]any {
	if incoming == nil {
		return nil
	}
	out := make(map[string]any, len(incoming))
	maps.Copy(out, incoming)
	if schema == nil {
		return out
	}
	for name, prop := range schema.Properties {
		if prop.IsSecretList() || !prop.IsSecret() {
			continue
		}
		value, ok := out[name]
		if !ok {
			continue
		}
		text, isString := value.(string)
		if !isString || text != SecretMask {
			continue
		}
		if previous, has := storedValue(stored, name); has {
			out[name] = previous
			continue
		}
		delete(out, name)
	}
	return out
}

// restoreSecretLists resolves editable placeholders against the saved list at the displayed revision.
func restoreSecretLists(schema *objects.PluginConfigSchema, stored, incoming map[string]any, revision string) error {
	if schema == nil {
		return nil
	}
	ref := secretListReferencePrefix(revision)
	for name, prop := range schema.Properties {
		if !prop.IsSecretList() {
			continue
		}
		items, ok := secretList(incoming[name])
		if !ok {
			continue
		}
		old, _ := secretList(stored[name])
		for i, item := range items {
			if !strings.HasPrefix(item, secretListRefPrefix) && item != SecretMask {
				continue
			}
			index, current := strings.CutPrefix(item, ref)
			j, err := strconv.Atoi(index)
			if !current || err != nil || j < 0 || j >= len(old) {
				return fmt.Errorf("secret list %q has changed or contains an invalid reference; reload plugin settings", name)
			}
			items[i] = old[j]
		}
		incoming[name] = items
	}
	return nil
}

func secretList(value any) ([]string, bool) {
	switch list := value.(type) {
	case []string:
		return append(make([]string, 0, len(list)), list...), true
	case []any:
		items := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			items = append(items, text)
		}
		return items, true
	default:
		return nil, false
	}
}

func storedValue(config map[string]any, name string) (any, bool) {
	if config == nil {
		return nil, false
	}
	value, ok := config[name]
	if !ok || value == nil {
		return nil, false
	}
	return value, true
}
