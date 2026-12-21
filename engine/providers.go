package engine

// providers.go re-exports the provider vocabulary from engine/config so
// embedding hosts never have to import the subpackage (issue WoCA#6): the
// capabilities they advertise and the configs they validate read off the
// same source of truth BuildModel consumes.
//
// Providers are exactly two: anthropic and openai — the two wire standards
// BuildModel can construct a model from. Vendor gateways (GLM, DeepSeek,
// ...) are deliberately NOT providers of their own: each exposes one of
// the two standards, so a user reaches them with the standard provider
// plus WithBaseURL (e.g. anthropic + open.bigmodel.cn/api/anthropic,
// openai + api.deepseek.com/v1). Model-name capabilities (context window,
// thinking levels) key on the model-name prefix, whatever the gateway.
//
// The domain is open at the edges: with WithChatModel the host injects a
// fully-built model instance and the provider string is informational
// only (prompt labels, the fallback build, the escalator) — a host label
// outside the set below is legal there. ValidProvider exists for hosts
// that store or broadcast provider strings and want to reject values
// BuildModel would refuse, without imposing that check on the
// informational-provider contract.

import "github.com/projanvil/woca/engine/config"

// The settable provider names, single-sourced from engine/config.
const (
	ProviderAnthropic = config.ProviderAnthropic
	ProviderOpenAI    = config.ProviderOpenAI
)

// Providers lists the provider names BuildModel accepts. Hosts generating
// capability manifests should derive them from this list, never from a
// hardcoded copy (stale copies are exactly what issue WoCA#6 reported).
func Providers() []config.Provider { return config.Providers() }

// ValidProvider reports whether name is a provider BuildModel accepts,
// returning the same error BuildModel would. For hosts validating stored
// configuration or advertised capabilities at config time; WithProvider
// deliberately stays unvalidated to keep the informational-provider
// contract (a host-injected ChatModel may carry any label).
func ValidProvider(name string) error { return config.ValidProvider(name) }
