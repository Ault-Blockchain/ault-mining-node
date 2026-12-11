package client

import (
	"fmt"
	"strconv"
	"strings"

	abci "github.com/cometbft/cometbft/abci/types"

	licensetypes "github.com/Ault-Blockchain/ault/v2/x/license/types"
	minertypes "github.com/Ault-Blockchain/ault/v2/x/miner/types"
)

type delegationEventCache struct {
	operator string
	active   map[uint64]struct{}
	pending  map[uint64]string
}

func newDelegationEventCache(operator string, licenses []uint64) *delegationEventCache {
	cache := &delegationEventCache{
		operator: operator,
		active:   make(map[uint64]struct{}, len(licenses)),
		pending:  make(map[uint64]string),
	}
	for _, id := range licenses {
		cache.active[id] = struct{}{}
	}
	return cache
}

func (c *delegationEventCache) licenses() []uint64 {
	ids := make([]uint64, 0, len(c.active))
	for id := range c.active {
		ids = append(ids, id)
	}
	return ids
}

func (c *delegationEventCache) applyEvents(events []abci.Event) error {
	for _, event := range events {
		switch event.Type {
		case minertypes.EventTypeBatchDelegate, minertypes.EventTypeBatchRedelegate, minertypes.EventTypeBatchCancelDelegation:
			var target string
			switch event.Type {
			case minertypes.EventTypeBatchDelegate:
				target = eventAttribute(event, minertypes.AttributeKeyOperator)
			case minertypes.EventTypeBatchRedelegate:
				target = eventAttribute(event, minertypes.AttributeKeyNewOperator)
			}
			// The chain emits the original Bech32 spelling, which can be uppercase.
			target = strings.ToLower(target)
			if target == "" && event.Type != minertypes.EventTypeBatchCancelDelegation {
				return fmt.Errorf("%s event missing target operator", event.Type)
			}

			for rawID := range strings.SplitSeq(eventAttribute(event, minertypes.AttributeKeyLicenseIDs), ",") {
				id, err := strconv.ParseUint(rawID, 10, 64)
				if err != nil {
					return fmt.Errorf("invalid license ID in %s event: %w", event.Type, err)
				}
				_, active := c.active[id]
				_, pending := c.pending[id]
				if active || pending || target == c.operator {
					c.pending[id] = target
				}
			}
		case minertypes.EventTypeOperatorUnregistered:
			operator := strings.ToLower(eventAttribute(event, minertypes.AttributeKeyOperator))
			if operator == "" {
				return fmt.Errorf("%s event missing operator", event.Type)
			}
			for id, target := range c.pending {
				if target == operator {
					delete(c.pending, id)
				}
			}
		case licensetypes.EventTypeRevokeLicense, licensetypes.EventTypeBurnLicense:
			id, err := strconv.ParseUint(eventAttribute(event, licensetypes.AttributeKeyID), 10, 64)
			if err != nil {
				return fmt.Errorf("invalid license ID in %s event: %w", event.Type, err)
			}
			delete(c.active, id)
			delete(c.pending, id)
		}
	}
	return nil
}

func (c *delegationEventCache) advanceEpoch() {
	for id, target := range c.pending {
		if target == c.operator {
			c.active[id] = struct{}{}
		} else {
			delete(c.active, id)
		}
	}
	clear(c.pending)
}

func eventAttribute(event abci.Event, key string) string {
	for _, attribute := range event.Attributes {
		if attribute.Key == key {
			return attribute.Value
		}
	}
	return ""
}
