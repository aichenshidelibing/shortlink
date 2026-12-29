package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

var errCacheUnavailable = errors.New("cache unavailable")

// incrWithTTLScript increments a counter and sets its TTL only when the key is
// newly created or lacks a TTL, avoiding sliding-window expiry resets on every hit.
var incrWithTTLScript = redis.NewScript(`
local count = redis.call("INCR", KEYS[1])
if count == 1 or redis.call("PTTL", KEYS[1]) < 0 then
	redis.call("PEXPIRE", KEYS[1], ARGV[1])
end
return count
`)

type CacheRepository struct {
	client *redis.Client
}

func NewCacheRepository(client *redis.Client) *CacheRepository {
	return &CacheRepository{client: client}
}

func (r *CacheRepository) ready() bool {
	return r != nil && r.client != nil
}

func (r *CacheRepository) GetLink(ctx context.Context, code string) (string, error) {
	if !r.ready() {
		return "", errCacheUnavailable
	}
	return r.client.Get(ctx, fmt.Sprintf("link:%s", code)).Result()
}

func (r *CacheRepository) SetLink(ctx context.Context, code, url string, ttl time.Duration) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.Set(ctx, fmt.Sprintf("link:%s", code), url, ttl).Err()
}

func (r *CacheRepository) DeleteLink(ctx context.Context, code string) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.Del(ctx, fmt.Sprintf("link:%s", code)).Err()
}

func (r *CacheRepository) RateLimitCheck(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	count, err := r.IncrementWithTTL(ctx, key, window)
	if err != nil {
		return false, err
	}
	return count <= int64(limit), nil
}

func (r *CacheRepository) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.Set(ctx, key, value, ttl).Err()
}

func (r *CacheRepository) Get(ctx context.Context, key string) (string, error) {
	if !r.ready() {
		return "", errCacheUnavailable
	}
	return r.client.Get(ctx, key).Result()
}

func (r *CacheRepository) Delete(ctx context.Context, key string) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.Del(ctx, key).Err()
}

func (r *CacheRepository) SetJSON(ctx context.Context, key string, value any, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return r.Set(ctx, key, string(data), ttl)
}

func (r *CacheRepository) GetJSON(ctx context.Context, key string, dest any) error {
	data, err := r.Get(ctx, key)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(data), dest)
}

func (r *CacheRepository) IncrementWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	if !r.ready() {
		return 0, errCacheUnavailable
	}
	ms := ttl.Milliseconds()
	if ms < 1 {
		ms = 1000
	}
	return incrWithTTLScript.Run(ctx, r.client, []string{key}, ms).Int64()
}

func (r *CacheRepository) GetSuffix(ctx context.Context) (string, error) {
	if !r.ready() {
		return "", errCacheUnavailable
	}
	return r.client.Get(ctx, "admin:suffix").Result()
}

func (r *CacheRepository) SetSuffix(ctx context.Context, suffix string, ttl time.Duration) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.Set(ctx, "admin:suffix", suffix, ttl).Err()
}

func (r *CacheRepository) DeleteSuffix(ctx context.Context) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.Del(ctx, "admin:suffix").Err()
}

func (r *CacheRepository) IncrementPV(ctx context.Context, linkID uint64, date string) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.Incr(ctx, fmt.Sprintf("stats:pv:%d:%s", linkID, date)).Err()
}

func (r *CacheRepository) AddUV(ctx context.Context, linkID uint64, date, ip string) error {
	if !r.ready() {
		return errCacheUnavailable
	}
	return r.client.PFAdd(ctx, fmt.Sprintf("stats:uv:%d:%s", linkID, date), ip).Err()
}
