package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/MosaviOrg/Mosavi-Go-Common/pushstream"
	"github.com/MosaviOrg/Mosavi-Go-Common/svcstream"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"go.uber.org/fx"
)

const (
	switchboardMsgTypePresence = "presence"
	switchboardPresenceOnline  = "online"
)

type switchboardMessageProbe struct {
	Type string `json:"type"`
}

type switchboardPresenceEvent struct {
	Type      string `json:"type"`
	Event     string `json:"event"`
	Pubkey    string `json:"pubkey"`
	DeviceID  string `json:"device_id,omitempty"`
	Timestamp int64  `json:"timestamp"`
}

// SwitchboardClient connects this service to Switchboard through Redis streams in Redis.SwitchboardDB:
// it consumes the messages Switchboard sends to this service (go-common svcstream) and writes pushes to clients to the
// ws-gateway shard stream (go-common pushstream).
type SwitchboardClient struct {
	config           config.Env
	switchboardRedis *infra.SwitchboardRedis
	incoming         chan []byte
	cancel           context.CancelFunc
	categoriesNorm   []string // normalized + validated at Start; nil means not started
	instanceID       string   // svcstream consumer name, set at Start
}

func NewSwitchboardClient(cfg config.Env, switchboardRedis *infra.SwitchboardRedis) *SwitchboardClient {
	return &SwitchboardClient{
		config:           cfg,
		switchboardRedis: switchboardRedis,
		incoming:         make(chan []byte, 256),
	}
}

func RegisterSwitchboard(lc fx.Lifecycle, client *SwitchboardClient, notifyService *NotifyService) {
	var cancel context.CancelFunc
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			var consumeCtx context.Context
			consumeCtx, cancel = context.WithCancel(context.Background())
			client.Start(consumeCtx)
			go dispatchSwitchboardMessages(client, notifyService)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			if cancel != nil {
				cancel()
			}
			client.Close()
			return nil
		},
	})
}

func (c *SwitchboardClient) Start(ctx context.Context) {
	// Fail-fast: SwitchboardCategories (or the degenerate single value SwitchboardCategory) is a mandatory
	// deployment-side env; start-up is not allowed when it is missing / blank. It is trimmed once at the validation entry and cached in
	// c.categoriesNorm, and all downstream callers read the cache directly.
	c.categoriesNorm = normalizeSwitchboardCategories(
		c.config.Switchboard.SwitchboardCategories,
		c.config.Switchboard.SwitchboardCategory,
	)
	if len(c.categoriesNorm) == 0 {
		panic("switchboard client: SwitchboardCategories/SwitchboardCategory env required")
	}
	c.instanceID = infra.InstanceID()

	ctx, c.cancel = context.WithCancel(ctx)
	go c.consumeStream(ctx)
}

func normalizeSwitchboardCategories(plural []string, singular string) []string {
	items := plural
	if len(items) == 0 && singular != "" {
		items = []string{singular}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (c *SwitchboardClient) Incoming() <-chan []byte {
	return c.incoming
}

func (c *SwitchboardClient) Close() {
	if c.cancel != nil {
		c.cancel()
	}
}

// consumeStream consumes the svcstream stream and delivers each message body to incoming for dispatchSwitchboardMessages.
// The stream name is the first category and all categories are registered; entries not delivered at shutdown are not
// acknowledged and are taken over by an instance of the same group.
func (c *SwitchboardClient) consumeStream(ctx context.Context) {
	log.Infof("switchboard stream client: consuming stream=%s instance=%s", svcstream.StreamKey(c.categoriesNorm[0]), c.instanceID)
	err := svcstream.Consumer{
		Client:     c.switchboardRedis.Stream,
		Service:    c.categoriesNorm[0],
		Categories: c.categoriesNorm,
		Name:       c.instanceID,
		Handle: func(ctx context.Context, payload []byte) error {
			select {
			case c.incoming <- payload:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		// svcstream's own levels: dropped entries ERROR, Redis retries WARN (rate-limited), per-entry retries DEBUG.
		Logger: log.KV(),
	}.Run(ctx)
	if err == nil || errors.Is(err, context.Canceled) {
		log.Infof("switchboard stream client: consumer stopped")
		return
	}
	log.Errorf("switchboard stream client: consumer stopped unexpectedly, no more presence events are received: stream=%s: %v",
		svcstream.StreamKey(c.categoriesNorm[0]), err)
}

// SendForward pushes data to the target pubkeys through the ws-gateway shard stream (go-common pushstream).
// An empty category means the first configured category. It writes only for users that are online in the gateway
// registry and skips offline ones; the client frames follow the SB rules.
// Moments pushes are already encrypted per user by this service (encryptKey + data), and SB does not apply application-layer encryption to moments, so no encryption frame is added.
func (c *SwitchboardClient) SendForward(ctx context.Context, category string, targetPubkeys []string, encryptKey string, data json.RawMessage) error {
	if len(targetPubkeys) == 0 {
		return errors.New("target pubkeys empty")
	}

	if strings.TrimSpace(category) == "" {
		if len(c.categoriesNorm) == 0 {
			return errors.New("switchboard client not initialized: categoriesNorm empty")
		}

		category = c.categoriesNorm[0]
	}

	offline, err := pushstream.Send(ctx, c.switchboardRedis.Stream, pushstream.Forward{
		Category:   category,
		EncryptKey: encryptKey,
		Data:       data,
		Pubkeys:    targetPubkeys,
	})
	if err != nil {
		return fmt.Errorf("switchboard stream send failed: %w", err)
	}

	log.Debugf("switchboard stream send: targets=%d, offline=%d, data_bytes=%d", len(targetPubkeys), len(offline), len(data))

	return nil
}

// dispatchSwitchboardMessages reads from the incoming channel and dispatches
// presence events to the NotifyService.
func dispatchSwitchboardMessages(client *SwitchboardClient, notifyService *NotifyService) {
	for msg := range client.Incoming() {
		dispatchSwitchboardMessage(msg, notifyService)
	}
}

// dispatchSwitchboardMessage handles one message of the incoming channel. It is the top level of the online
// trigger: a failure is logged here, once; a panic is recovered and logged with its stack, and the dispatcher goes
// on with the next message.
func dispatchSwitchboardMessage(msg []byte, notifyService *NotifyService) {
	apiCtx := apicontext.New()
	// The lines of this message (and its panic, if any) carry its trace id
	defer log.BindTraceIds(apiCtx.TraceId, "")()
	defer func() {
		if r := recover(); r != nil {
			log.RecoveredPanic("switchboard presence dispatcher", r)
		}
	}()

	var probe switchboardMessageProbe
	if err := json.Unmarshal(msg, &probe); err != nil {
		log.Warnf("switchboard: invalid payload: %v", err)
		return
	}
	if probe.Type != switchboardMsgTypePresence {
		return
	}
	var presence switchboardPresenceEvent
	if err := json.Unmarshal(msg, &presence); err != nil {
		log.Warnf("switchboard: invalid presence payload: %v", err)
		return
	}
	if presence.Event != switchboardPresenceOnline {
		return
	}
	reqBody := &req.OnlineTriggerRequest{Pubkey: presence.Pubkey}
	if err := reqBody.Validate(); err != nil {
		log.Warnf("switchboard: invalid pubkey %s: %v", logmask.Pubkey(presence.Pubkey), err)
		return
	}
	if err := notifyService.HandleOnlineTrigger(apiCtx, reqBody); err != nil {
		log.Errorf("switchboard: online trigger failed: pubkey=%s: %v", logmask.Pubkey(presence.Pubkey), err)
	}
}
