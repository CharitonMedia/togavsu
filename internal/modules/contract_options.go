package modules

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// States of a ContractLinkOption.
const (
	LinkLinked        = "linked"
	LinkReady         = "ready"
	LinkNeedsApproval = "needs_approval"
	LinkModuleOff     = "module_off"
	LinkProviderTaken = "provider_taken"
	LinkNoProvider    = "no_provider"
)

const (
	scopeContractCall    = "contracts:call"
	scopeContractProvide = "contracts:provide"
)

// ContractLinkOption is one provider a module could use for a contract it consumes, and
// whether an admin can link the two now.
type ContractLinkOption struct {
	Contract     string `json:"contract"`
	ConsumerID   string `json:"consumer_id"`
	ConsumerName string `json:"consumer_name"`
	// ProviderID and ProviderName are blank in state no_provider.
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	State        string `json:"state"`
	// LinkID is blank unless the state is linked.
	LinkID    string       `json:"link_id"`
	BlockedBy *LinkBlocker `json:"blocked_by"`
}

// LinkBlocker is the module that keeps an option from being linked, and the permission
// it still needs when that is the reason.
type LinkBlocker struct {
	ModuleID   string `json:"module_id"`
	ModuleName string `json:"module_name"`
	Permission string `json:"permission"`
}

// contractPhrases say in plain words what a contract is for, after "for".
var contractPhrases = map[string]string{
	"phone.provider.v1":     "calls",
	"sms.provider.v1":       "sending texts through a carrier",
	"sms.send.v1":           "sending texts",
	"meetings.provider.v1":  "online meetings",
	"intake.handoff.v1":     "sending callers to intake",
	"signature.request.v1":  "signatures",
	"documents.generate.v1": "making documents",
	"processor.payment.v1":  "taking payments",
}

// ContractPhrase is what contract is for in plain words, or its name when the core
// doesn't know it.
func ContractPhrase(contract string) string {
	if phrase, ok := contractPhrases[contract]; ok {
		return phrase
	}
	return contract
}

// For is what the option's contract is for in plain words.
func (o ContractLinkOption) For() string { return ContractPhrase(o.Contract) }

// displayName is the module's name, or its id when the manifest has none.
func (in *Installed) displayName() string {
	if in.Manifest.Name != "" {
		return in.Manifest.Name
	}
	return in.ID
}

// checkLink decides whether consumer can be linked to provider for contract, given every
// provider already linked for it. It returns the option's state, what blocks it, and the
// refusal LinkContract answers with. ContractLinkOptions and LinkContract both call it, so
// the list never offers a link that is then refused.
func checkLink(contract string, consumer, provider *Installed, linked []*Installed) (string, *LinkBlocker, error) {
	blocked := func(state string, by *Installed, permission string, err error) (string, *LinkBlocker, error) {
		return state, &LinkBlocker{ModuleID: by.ID, ModuleName: by.displayName(), Permission: permission}, err
	}
	sides := []struct {
		in             *Installed
		role, field    string
		scope, purpose string
	}{
		{consumer, "consumer", "consumer_id", scopeContractCall, "use other modules"},
		{provider, "provider", "provider_id", scopeContractProvide, "provide services"},
	}
	for _, side := range sides {
		if side.in.Status == StatusAwaiting {
			return blocked(LinkNeedsApproval, side.in, side.scope, domain.NotFound(side.role))
		}
		if !side.in.Enabled {
			return blocked(LinkModuleOff, side.in, "", domain.NotFound(side.role))
		}
	}
	for _, side := range sides {
		if !side.in.Approved[side.scope] {
			return blocked(LinkNeedsApproval, side.in, side.scope,
				domain.Invalid(side.field, side.in.displayName()+" needs its permission to "+side.purpose+" approved first."))
		}
	}
	if !consumer.Manifest.ConsumesContract(contract) {
		return "", nil, domain.Invalid("consumer_id", consumer.displayName()+" doesn't ask another module for "+ContractPhrase(contract)+".")
	}
	offer, ok := provider.Manifest.Provide(contract)
	if !ok {
		return "", nil, domain.Invalid("provider_id", provider.displayName()+" doesn't provide "+ContractPhrase(contract)+".")
	}
	// One provider per contract for the firm, unless every one of them declares many.
	for _, other := range linked {
		if other.ID == provider.ID {
			continue
		}
		if theirs, ok := other.Manifest.Provide(contract); !ok || !theirs.Many || !offer.Many {
			return blocked(LinkProviderTaken, other, "", domain.Conflict(provider.displayName()+" can't be linked while "+
				other.displayName()+" is. Unlink "+other.displayName()+" first."))
		}
	}
	return LinkReady, nil, nil
}

// linkedProviders are the modules linked as a provider of contract, for any consumer. One
// whose package can't be read comes back with its id alone, which allows no other provider.
func (s *Service) linkedProviders(ctx context.Context, contract string) ([]*Installed, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT DISTINCT provider_id FROM core.module_contract_links WHERE contract = $1 ORDER BY provider_id`, contract)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]*Installed, len(ids))
	for i, id := range ids {
		if out[i], err = s.Installed(ctx, id); err != nil {
			out[i] = &Installed{ID: id}
		}
	}
	return out, nil
}

// linkableModules are the modules a contract link can name: installed, turned off, or
// waiting for an admin to decide their permissions. One whose package can't be read is
// left out.
func (s *Service) linkableModules(ctx context.Context) ([]*Installed, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+modSelect+` FROM core.modules WHERE status IN ('installed', 'disabled', 'awaiting_approval') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var mods []modRow
	for rows.Next() {
		r, err := scanMod(rows)
		if err != nil {
			return nil, err
		}
		mods = append(mods, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []*Installed
	for _, r := range mods {
		if r.Status == StatusAwaiting {
			if pkg, err := s.loadPackage(ctx, r.PackageID); err == nil {
				out = append(out, &Installed{ID: r.ID, Version: r.Version, Status: r.Status, Manifest: pkg.Manifest})
			}
			continue
		}
		in, err := s.Installed(ctx, r.ID)
		if errors.Is(err, errInstalledManifest) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, nil
}

// ContractLinkOptions lists, for each module and each contract it consumes, every installed
// module that provides the contract and whether the two can be linked now. A contract with
// no provider gives one no_provider entry. A link whose modules no longer declare the
// contract is still listed, so it can be removed.
func (s *Service) ContractLinkOptions(ctx context.Context, p domain.Principal) ([]ContractLinkOption, error) {
	links, err := s.ListContractLinks(ctx, p)
	if err != nil {
		return nil, err
	}
	mods, err := s.linkableModules(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]*Installed{}
	for _, in := range mods {
		byID[in.ID] = in
	}
	module := func(id string) *Installed {
		if in, ok := byID[id]; ok {
			return in
		}
		return &Installed{ID: id}
	}
	linkID := map[ContractLinkWrite]string{}
	linked := map[string][]*Installed{}
	for _, l := range links {
		linkID[ContractLinkWrite{Contract: l.Contract, ConsumerID: l.ConsumerID, ProviderID: l.ProviderID}] = l.ID
		if in := module(l.ProviderID); !slices.ContainsFunc(linked[l.Contract], func(o *Installed) bool { return o.ID == in.ID }) {
			linked[l.Contract] = append(linked[l.Contract], in)
		}
	}
	out := []ContractLinkOption{}
	add := func(contract string, consumer, provider *Installed) {
		key := ContractLinkWrite{Contract: contract, ConsumerID: consumer.ID, ProviderID: provider.ID}
		opt := ContractLinkOption{Contract: contract, ConsumerID: consumer.ID, ConsumerName: consumer.displayName(),
			ProviderID: provider.ID, ProviderName: provider.displayName(), State: LinkLinked, LinkID: linkID[key]}
		if opt.LinkID == "" {
			opt.State, opt.BlockedBy, _ = checkLink(contract, consumer, provider, linked[contract])
		}
		delete(linkID, key)
		out = append(out, opt)
	}
	for _, consumer := range mods {
		seen := map[string]bool{}
		for _, uses := range consumer.Manifest.Consumes {
			if seen[uses.Contract] {
				continue
			}
			seen[uses.Contract] = true
			found := false
			for _, provider := range mods {
				if _, ok := provider.Manifest.Provide(uses.Contract); ok && provider.ID != consumer.ID {
					found = true
					add(uses.Contract, consumer, provider)
				}
			}
			if !found {
				out = append(out, ContractLinkOption{Contract: uses.Contract, ConsumerID: consumer.ID, ConsumerName: consumer.displayName(), State: LinkNoProvider})
			}
		}
	}
	for _, l := range links {
		if _, left := linkID[ContractLinkWrite{Contract: l.Contract, ConsumerID: l.ConsumerID, ProviderID: l.ProviderID}]; left {
			add(l.Contract, module(l.ConsumerID), module(l.ProviderID))
		}
	}
	key := func(o ContractLinkOption) string {
		return strings.Join([]string{strings.ToLower(o.ConsumerName), o.ConsumerID, o.Contract, strings.ToLower(o.ProviderName), o.ProviderID}, "\x00")
	}
	sort.SliceStable(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
	return out, nil
}
