package snapshot

import (
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// IssueMCPSecretUndecryptable means an MCP server's credential could not be
// opened; the server is dropped.
const IssueMCPSecretUndecryptable IssueKind = "mcp_secret_undecryptable" //nolint:gosec // an issue name

// sealedOpener opens values written with Seal. *secrets.Cipher satisfies it.
type sealedOpener interface {
	Open(ciphertext, label string) ([]byte, error)
}

// MCPSecretLabel binds a server's sealed credential to its row and address, so
// it can never be sent anywhere else.
func MCPSecretLabel(id, url string) string { return "mcp_server:" + id + ":" + url }

// attachMCP gives each key the enabled servers of its own org it was granted. A
// server whose credential cannot be opened is left out, never called without it.
func (s *Snapshot) attachMCP(servers []store.MCPServer, grants []store.MCPGrant, dec Decrypter) {
	byID := map[string]*MCPServer{}
	for _, m := range servers {
		if !m.Enabled {
			continue
		}
		sm := &MCPServer{ID: m.ID, OrgID: m.OrgID, Slug: m.Slug, Name: m.Name, URL: m.URL, AuthHeader: m.AuthHeader}
		if m.Secret != "" {
			o, ok := dec.(sealedOpener)
			if ok {
				plain, err := o.Open(m.Secret, MCPSecretLabel(m.ID, m.URL))
				ok = err == nil
				sm.Secret = secrets.NewSecret(string(plain))
			}
			if !ok {
				s.issues = append(s.issues, Issue{Kind: IssueMCPSecretUndecryptable, Resource: "mcp_server", ID: m.ID, Detail: "credential cannot be decrypted; server dropped"})
				continue
			}
		}
		byID[m.ID] = sm
	}
	s.keyMCP = map[string][]*MCPServer{}
	for _, g := range grants {
		k, m := s.keysByID[g.KeyID], byID[g.ServerID]
		if k != nil && m != nil && k.OrgID == m.OrgID {
			s.keyMCP[k.ID] = append(s.keyMCP[k.ID], m)
		}
	}
	for _, list := range s.keyMCP {
		slices.SortFunc(list, func(a, b *MCPServer) int { return strings.Compare(a.Slug, b.Slug) })
	}
}
