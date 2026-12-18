package main

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/region"
)

const (
	defaultOutboxRetention      = 24 * time.Hour
	defaultClaimRetention       = 7 * 24 * time.Hour
	defaultPipelineRunRetention = 7 * 24 * time.Hour
)

// runRetentionSweeps is the existing hourly server maintenance tick. Memory,
// outbox/pipeline/claim pruning, message retention and member expiry are
// independent: disabling or failing one must not disable the others. Never
// delete undelivered outbox rows, active claims, pending/running pipeline runs,
// unacknowledged messages, or currently-listening members.
func runRetentionSweeps(ctx context.Context, log *slog.Logger, mem *memory.Store, reg *region.Store, memoryDays, memberExpiryDays int) {
	if mem != nil {
		if memoryDays > 0 {
			n, err := mem.SweepRetention(ctx, time.Duration(memoryDays)*24*time.Hour)
			if err != nil {
				log.Error("retention sweep failed", "err", err)
			} else if n > 0 {
				log.Info("retention sweep", "rows", n)
			}
		}
		if n, err := mem.SweepOutbox(ctx, defaultOutboxRetention); err != nil {
			log.Error("outbox sweep failed", "err", err)
		} else if n > 0 {
			log.Info("outbox sweep", "rows", n)
		}
		if n, err := mem.SweepPipelineRuns(ctx, defaultPipelineRunRetention); err != nil {
			log.Error("pipeline run sweep failed", "err", err)
		} else if n > 0 {
			log.Info("pipeline run sweep", "rows", n)
		}
	}
	if reg == nil {
		return
	}
	if memberExpiryDays > 0 {
		n, err := reg.ExpireMembers(ctx, time.Duration(memberExpiryDays)*24*time.Hour)
		if err != nil {
			log.Error("member expiry sweep failed", "err", err)
		} else if n > 0 {
			log.Info("member expiry sweep", "count", n)
		}
	}
	if n, err := reg.SweepClaims(ctx, defaultClaimRetention); err != nil {
		log.Error("claim sweep failed", "err", err)
	} else if n > 0 {
		log.Info("claim sweep", "rows", n)
	}
	if reg.MessageRetention <= 0 {
		return
	}
	seen := map[string]bool{}
	if regNS, err := reg.AllNamespaces(ctx); err != nil {
		log.Error("message retention namespaces failed", "err", err)
	} else {
		for _, ns := range regNS {
			seen[ns] = true
		}
	}
	if msgNS, err := reg.MessageNamespaces(ctx); err != nil {
		log.Error("message retention archive namespaces failed", "err", err)
	} else {
		for _, ns := range msgNS {
			seen[ns] = true
		}
	}
	nss := make([]string, 0, len(seen))
	for ns := range seen {
		nss = append(nss, ns)
	}
	sort.Strings(nss)
	for _, ns := range nss {
		n, err := reg.SweepMessageRetention(ctx, ns)
		if err != nil {
			log.Error("message retention sweep failed", "ns", ns, "err", err)
		} else if n > 0 {
			log.Info("message retention sweep", "ns", ns, "rows", n)
		}
	}
}
