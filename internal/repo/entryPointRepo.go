package repo

import (
	"fmt"
	"strconv"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
)

type EntryPointRepo struct {
	RedisRepo *infra.Redis
}

func NewEntryPointRepo(redis *infra.Redis) *EntryPointRepo {
	return &EntryPointRepo{
		RedisRepo: redis,
	}
}

// RecordEnterPoint records the entry point at which a user enters the Moments square
func (r *EntryPointRepo) RecordEnterPoint(ctx *apicontext.ApiContext, userPubkey string, lastPostID string) error {
	ctx.Trace()

	key := fmt.Sprintf("user:enter_point:%s", userPubkey)
	enterAtMs := time.Now().UnixMilli()

	// Store the entry point information in a Redis Hash
	fields := map[string]interface{}{
		"lastPostId": lastPostID,
		"enterAtMs":  enterAtMs,
		"updatedAt":  enterAtMs,
	}

	err := r.RedisRepo.Client.HMSet(key, fields).Err()
	if err != nil {
		// Returned to the caller, which logs it where it is handled
		return err
	}

	// Set a 7-day expiry
	ttl := 7 * 24 * time.Hour
	err = r.RedisRepo.Client.Expire(key, ttl).Err()
	if err != nil {
		// A TTL failure does not affect the main function; just log it
		log.Warnf("failed to set the TTL of the enter point of user %s: %v", logmask.Pubkey(userPubkey), err)
	}

	log.Debugf("recorded enter point: user=%s, last_post_id=%s, enter_at=%d",
		logmask.Pubkey(userPubkey), lastPostID, enterAtMs)

	return nil
}

// GetEnterPoint returns the entry point information of a user
func (r *EntryPointRepo) GetEnterPoint(ctx *apicontext.ApiContext, userPubkey string) (string, int64, error) {
	ctx.Trace()

	key := fmt.Sprintf("user:enter_point:%s", userPubkey)

	// Get all fields of the Hash
	result, err := r.RedisRepo.Client.HMGet(key, "lastPostId", "enterAtMs").Result()
	if err != nil {
		// Returned to the caller, which logs it where it is handled
		return "", 0, err
	}

	// Check whether any data exists
	if result[0] == nil || result[1] == nil {
		// No entry point record
		return "", 0, nil
	}

	lastPostID, ok := result[0].(string)
	if !ok {
		lastPostID = ""
	}

	enterAtMsStr, ok := result[1].(string)
	if !ok {
		return lastPostID, 0, nil
	}

	enterAtMs, err := strconv.ParseInt(enterAtMsStr, 10, 64)
	if err != nil {
		log.Errorf("failed to parse enterAtMs of the enter point of user %s: %v", logmask.Pubkey(userPubkey), err)
		return lastPostID, 0, nil
	}

	return lastPostID, enterAtMs, nil
}

// RecordQueryNotifyPoint records the time point at which a user fetched unread updates
func (r *EntryPointRepo) RecordQueryNotifyPoint(ctx *apicontext.ApiContext, userPubkey string, lastInteractionID string) error {
	ctx.Trace()

	key := fmt.Sprintf("user:query_notify_point:%s", userPubkey)
	enterAtMs := time.Now().UnixMilli()

	// Store the entry point information in a Redis Hash
	fields := map[string]interface{}{
		"lastInteractionId": lastInteractionID,
		"enterAtMs":         enterAtMs,
		"updatedAt":         enterAtMs,
	}

	err := r.RedisRepo.Client.HMSet(key, fields).Err()
	if err != nil {
		// Returned to the caller, which logs it where it is handled
		return err
	}

	// Set a 7-day expiry
	ttl := 7 * 24 * time.Hour
	err = r.RedisRepo.Client.Expire(key, ttl).Err()
	if err != nil {
		// A TTL failure does not affect the main function; just log it
		log.Warnf("failed to set the TTL of the query-notify point of user %s: %v", logmask.Pubkey(userPubkey), err)
	}

	log.Debugf("recorded query-notify point: user=%s, last_interaction_id=%s, enter_at=%d",
		logmask.Pubkey(userPubkey), lastInteractionID, enterAtMs)

	return nil
}

// GetQueryNotifyPoint returns the time point information at which a user fetched unread updates
func (r *EntryPointRepo) GetQueryNotifyPoint(ctx *apicontext.ApiContext, userPubkey string) (string, int64, error) {
	ctx.Trace()

	key := fmt.Sprintf("user:query_notify_point:%s", userPubkey)

	// Get all fields of the Hash
	result, err := r.RedisRepo.Client.HMGet(key, "lastInteractionId", "enterAtMs").Result()
	if err != nil {
		// Returned to the caller, which logs it where it is handled
		return "", 0, err
	}

	// Check whether any data exists
	if result[0] == nil || result[1] == nil {
		// No entry point record
		return "", 0, nil
	}

	lastPostID, ok := result[0].(string)
	if !ok {
		lastPostID = ""
	}

	enterAtMsStr, ok := result[1].(string)
	if !ok {
		return lastPostID, 0, nil
	}

	enterAtMs, err := strconv.ParseInt(enterAtMsStr, 10, 64)
	if err != nil {
		log.Errorf("failed to parse enterAtMs of the query-notify point of user %s: %v", logmask.Pubkey(userPubkey), err)
		return lastPostID, 0, nil
	}

	return lastPostID, enterAtMs, nil
}
