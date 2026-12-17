package agentsdk

import (
	"maps"
	"slices"

	"github.com/unaquatic/catalog/gateway"
)

// ProviderName is the provider's name, as the catalog names providers.
const ProviderName = "Claude Agent SDK"

// WithProvider returns a copy of c with provider ProviderID, at an endpoint
// of Format, offering the models of c's provider SourceProvider, each by the
// ID that provider sends, and listing it among their providers. Their
// variants are left out, as are the endpoints, body fields and headers of
// their own: the CLI makes its requests itself. It returns c when c lists
// ProviderID already, as a models file may.
func WithProvider(c *gateway.Catalog) *gateway.Catalog {
	if _, ok := c.Providers[ProviderID]; ok {
		return c
	}
	out := *c
	out.Providers = maps.Clone(c.Providers)
	out.Models = maps.Clone(c.Models)
	if out.Providers == nil {
		out.Providers = make(map[gateway.ProviderID]gateway.Provider)
	}
	src := c.Providers[SourceProvider]
	p := gateway.Provider{
		ID:       ProviderID,
		Name:     ProviderName,
		Kind:     gateway.KindGateway,
		Type:     gateway.ProviderCommunity,
		Endpoint: gateway.Endpoint{Format: Format, API: Command},
		Doc:      DocURL,
		Models:   make(map[gateway.ModelID]gateway.Offering, len(src.Models)),
	}
	for id, off := range src.Models {
		off.ProviderOptions = gateway.ProviderOptions{ID: off.ProviderOptions.ID, Name: off.ProviderOptions.Name}
		off.Variants = nil
		p.Models[id] = off
		if m, ok := out.Models[id]; ok {
			if i, has := slices.BinarySearch(m.Providers, ProviderID); !has {
				m.Providers = slices.Insert(slices.Clone(m.Providers), i, ProviderID)
				out.Models[id] = m
			}
		}
	}
	out.Providers[ProviderID] = p
	return &out
}
