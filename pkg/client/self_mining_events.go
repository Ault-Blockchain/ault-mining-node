package client

import (
	"fmt"
	"strconv"
	"strings"

	abci "github.com/cometbft/cometbft/abci/types"

	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

type selfMiningEventCache struct {
	owner        string
	active       map[uint64]struct{}
	transfers    map[uint64]bool
	delegations  map[uint64]string
	initialBlock bool
	published    []uint64
}

func newSelfMiningEventCache(owner string, licenses []uint64) *selfMiningEventCache {
	cache := &selfMiningEventCache{
		owner:        owner,
		active:       make(map[uint64]struct{}, len(licenses)),
		transfers:    make(map[uint64]bool),
		delegations:  make(map[uint64]string),
		initialBlock: true,
	}
	for _, id := range licenses {
		cache.active[id] = struct{}{}
	}
	return cache
}

func (c *selfMiningEventCache) licenses() []uint64 {
	if c.published == nil {
		c.published = make([]uint64, 0, len(c.active))
		for id := range c.active {
			c.published = append(c.published, id)
		}
	}
	return c.published
}

func (c *selfMiningEventCache) setActive(id uint64, active bool) {
	_, current := c.active[id]
	if current == active {
		return
	}
	if active {
		c.active[id] = struct{}{}
	} else {
		delete(c.active, id)
	}
	c.published = nil
}

func (c *selfMiningEventCache) advanceEpoch() {
	for id, owned := range c.transfers {
		c.setActive(id, owned)
	}
	for id, operator := range c.delegations {
		c.setActive(id, operator == "")
	}
	clear(c.transfers)
	clear(c.delegations)
}

func (c *selfMiningEventCache) applyEvents(events []abci.Event) error {
	for _, event := range events {
		switch event.Type {
		case licensetypes.EventTypeMintLicense, licensetypes.EventTypeTransferLicense,
			licensetypes.EventTypeRevokeLicense, licensetypes.EventTypeBurnLicense:
			if err := c.applyOwnershipEvent(event); err != nil {
				return err
			}
		case licensetypes.EventTypeBatchMintLicense:
			if err := c.applyBatchMint(event); err != nil {
				return err
			}
		case minertypes.EventTypeBatchDelegate, minertypes.EventTypeBatchRedelegate, minertypes.EventTypeBatchCancelDelegation:
			if err := c.queueDelegation(event); err != nil {
				return err
			}
		case minertypes.EventTypeOperatorUnregistered:
			operator := strings.ToLower(eventAttribute(event, minertypes.AttributeKeyOperator))
			for id, target := range c.delegations {
				if target == operator && operator != "" {
					delete(c.delegations, id)
				}
			}
		}
	}
	return nil
}

func (c *selfMiningEventCache) applyOwnershipEvent(event abci.Event) error {
	toOwner := strings.EqualFold(eventAttribute(event, licensetypes.AttributeKeyTo), c.owner)
	fromOwner := strings.EqualFold(eventAttribute(event, licensetypes.AttributeKeyFrom), c.owner)
	if event.Type == licensetypes.EventTypeMintLicense && !toOwner || event.Type == licensetypes.EventTypeTransferLicense && !fromOwner && !toOwner {
		return nil
	}
	id, err := strconv.ParseUint(eventAttribute(event, licensetypes.AttributeKeyID), 10, 64)
	if err != nil {
		return fmt.Errorf("invalid license ID in %s event: %w", event.Type, err)
	}

	switch event.Type {
	case licensetypes.EventTypeMintLicense:
		c.setActive(id, true)
	case licensetypes.EventTypeTransferLicense:
		// The committed ownership query already includes these transfers, but
		// mining rights stay with the first sender through the snapshot epoch.
		if _, queued := c.transfers[id]; c.initialBlock && !queued {
			c.setActive(id, fromOwner)
		}
		c.transfers[id] = toOwner
	default:
		c.setActive(id, false)
		delete(c.transfers, id)
		delete(c.delegations, id)
	}
	return nil
}

func (c *selfMiningEventCache) applyBatchMint(event abci.Event) error {
	recipients := strings.Split(eventAttribute(event, licensetypes.AttributeKeyRecipients), ",")
	first, firstErr := strconv.ParseUint(eventAttribute(event, licensetypes.AttributeKeyFirstID), 10, 64)
	last, lastErr := strconv.ParseUint(eventAttribute(event, licensetypes.AttributeKeyLastID), 10, 64)
	if firstErr != nil || lastErr != nil || last < first || last-first != uint64(len(recipients)-1) {
		return fmt.Errorf("invalid ID range in batch mint event")
	}
	for i, recipient := range recipients {
		if strings.EqualFold(recipient, c.owner) {
			c.setActive(first+uint64(i), true)
		}
	}
	return nil
}

func (c *selfMiningEventCache) queueDelegation(event abci.Event) error {
	if !strings.EqualFold(eventAttribute(event, minertypes.AttributeKeyOwner), c.owner) {
		return nil
	}
	var operator string
	switch event.Type {
	case minertypes.EventTypeBatchDelegate:
		operator = eventAttribute(event, minertypes.AttributeKeyOperator)
	case minertypes.EventTypeBatchRedelegate:
		operator = eventAttribute(event, minertypes.AttributeKeyNewOperator)
	}
	if operator == "" && event.Type != minertypes.EventTypeBatchCancelDelegation {
		return fmt.Errorf("%s event missing target operator", event.Type)
	}
	operator = strings.ToLower(operator)
	for rawID := range strings.SplitSeq(eventAttribute(event, minertypes.AttributeKeyLicenseIDs), ",") {
		id, err := strconv.ParseUint(rawID, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid license ID in %s event: %w", event.Type, err)
		}
		c.delegations[id] = operator
	}
	return nil
}
