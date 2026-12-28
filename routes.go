package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"pkg.jsn.cam/abacus/utils"
)

// Handlers don't stop their Redis commands when the client leaves, so a hit
// still counts.
var ctx = context.Background()

// batcher is for the two busiest commands, counting a hit and reading a value.
var batcher *utils.Batcher

func HitView(c *gin.Context) {
	if value, ok := hit(c); ok {
		replyValue(c, value)
	}
}

func HitShieldView(c *gin.Context) {
	if value, ok := hit(c); ok {
		// GitHub's image proxy caches badges otherwise.
		c.Header("Cache-Control", "max-age=0, no-cache, no-store, must-revalidate")
		replyBadge(c, value)
	}
}

func GetView(c *gin.Context) {
	if value, ok := get(c); ok {
		replyValue(c, value)
	}
}

func GetShieldView(c *gin.Context) {
	if value, ok := get(c); ok {
		replyBadge(c, value)
	}
}

// hit counts one hit and returns the new value. If it can't, it answers the
// request itself and returns false.
func hit(c *gin.Context) (int64, bool) {
	dbKey := utils.CounterKey(c)
	if dbKey == "" {
		return 0, false
	}

	var value *redis.IntCmd
	err := batcher.Do(func(p redis.Pipeliner) {
		value = p.Incr(ctx, dbKey)
		p.Expire(ctx, dbKey, utils.BaseTTLPeriod) // a counter in use never expires
	})
	if err != nil || value.Err() != nil {
		utils.Fail(c, http.StatusInternalServerError, "Failed to get data. Try again later.")
		return 0, false
	}

	utils.ValueEventServer.Send(dbKey, int(value.Val()))

	return value.Val(), true
}

// get returns the counter's value, at most GET_CACHE_TTL old. If it can't, it
// answers the request itself and returns false.
func get(c *gin.Context) (int64, bool) {
	dbKey := utils.CounterKey(c)
	if dbKey == "" {
		return 0, false
	}

	value, err := utils.GetCacheV.Fetch(dbKey, readCounter)
	if errors.Is(err, redis.Nil) {
		utils.Fail(c, http.StatusNotFound, "Key not found")
		return 0, false
	}
	if err != nil {
		utils.Fail(c, http.StatusInternalServerError, "Failed to get data. Try again later.")
		return 0, false
	}

	return value, true
}

// readCounter also pushes the expiry back, so a counter that is still being
// read never expires.
func readCounter(dbKey string) (int64, error) {
	var value *redis.StringCmd
	err := batcher.Do(func(p redis.Pipeliner) {
		value = p.GetEx(ctx, dbKey, utils.BaseTTLPeriod)
	})
	if err != nil {
		return 0, err
	}

	return value.Int64()
}

func replyValue(c *gin.Context, value int64) {
	if c.Query("callback") != "" {
		c.JSONP(http.StatusOK, gin.H{"value": value})
		return
	}

	c.Data(http.StatusOK, "application/json; charset=utf-8", fmt.Appendf(nil, `{"value":%d}`, value))
}

func replyBadge(c *gin.Context, value int64) {
	svg, err := utils.GenerateBadge(c, value)
	if err != nil {
		utils.Fail(c, http.StatusInternalServerError, err.Error())
		return
	}

	c.Data(http.StatusOK, "image/svg+xml", svg)
}

// StreamValueView sends the counter's value now and each time it changes.
func StreamValueView(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no") // proxies should pass events on at once

	dbKey := utils.CounterKey(c)
	if dbKey == "" {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	// Send the headers now, so the client knows it is connected even if the
	// counter doesn't exist yet and there is no value to send.
	c.Writer.Flush()

	// Subscribe before reading the current value, so no update is missed.
	updates := utils.ValueEventServer.Subscribe(dbKey)
	defer utils.ValueEventServer.Unsubscribe(dbKey, updates)

	value, err := Client.Get(ctx, dbKey).Int()
	if err == nil {
		if !sendEvent(c.Writer, value) {
			return
		}
	} else if !errors.Is(err, redis.Nil) {
		log.Printf("Reading %s for a new stream failed: %v", dbKey, err)
	}

	for {
		select {
		case <-c.Request.Context().Done():
			return
		case value, open := <-updates:
			if !open || !sendEvent(c.Writer, value) {
				return
			}
		}
	}
}

// streamTimeout is how long a client can take nothing at all before its stream
// ends. A slow client keeps its stream, and skips values.
var streamTimeout = 30 * time.Second

// sendEvent returns false if the client is gone or stuck.
func sendEvent(w http.ResponseWriter, value int) bool {
	start := time.Now()
	conn := http.NewResponseController(w)
	conn.SetWriteDeadline(start.Add(streamTimeout))

	_, err := fmt.Fprintf(w, "data: {\"value\":%d}\n\n", value)
	conn.Flush()
	conn.SetWriteDeadline(time.Time{}) // or HTTP/2 ends the stream even if nothing is waiting

	if time.Since(start) >= streamTimeout {
		utils.SSEClientDrops.Inc()
		return false
	}

	return err == nil
}

func CreateRandomView(c *gin.Context) {
	c.Params = gin.Params{
		{Key: "namespace", Value: utils.RandomName(16)},
		{Key: "key", Value: utils.RandomName(16)},
	}
	CreateView(c)
}

func CreateView(c *gin.Context) {
	dbKey := utils.CounterKey(c)
	if dbKey == "" {
		return
	}

	value, err := strconv.Atoi(c.DefaultQuery("initializer", "0"))
	if err != nil {
		utils.Fail(c, http.StatusBadRequest, "initializer must be a number")
		return
	}

	adminKey := uuid.NewString()
	created, err := utils.CreateWithAdmin.Run(ctx, Client,
		[]string{dbKey, utils.AdminKey(dbKey)},
		value, utils.BaseTTLSeconds, adminKey).Bool()
	if err != nil {
		utils.Fail(c, http.StatusInternalServerError, "Failed to create. Try again later.")
		return
	}

	if !created {
		utils.Fail(c, http.StatusConflict, "Key already exists, please use a different key.")
		return
	}

	utils.ValueEventServer.Send(dbKey, value)

	namespace, key := utils.NamespaceAndKey(c)
	c.JSON(http.StatusCreated, gin.H{
		"key":       key,
		"namespace": namespace,
		"admin_key": adminKey,
		"value":     value,
	})
}

func InfoView(c *gin.Context) { // todo: write docs on what negative values mean (https://redis.io/commands/ttl/)
	dbKey := utils.UncheckedCounterKey(c)
	if dbKey == "" {
		return
	}

	pipe := Client.Pipeline()
	hasAdmin := pipe.Exists(ctx, utils.AdminKey(dbKey))
	ttl := pipe.TTL(ctx, dbKey)

	// Last, because Exec returns the first error, and a missing counter is one.
	get := pipe.Get(ctx, dbKey)

	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		utils.Fail(c, http.StatusInternalServerError, "Failed to get data. Try again later.")
		return
	}

	expiresIn := ttl.Val()
	exists := expiresIn != -2
	value := -1
	if exists {
		value, _ = get.Int()
	}

	c.JSON(http.StatusOK, gin.H{
		"value":       value,
		"full_key":    dbKey,
		"is_genuine":  hasAdmin.Val() == 0,
		"expires_in":  expiresIn.Seconds(),
		"expires_str": expiresIn.String(),
		"exists":      exists,
	})
}

func DeleteView(c *gin.Context) {
	dbKey := utils.UncheckedCounterKey(c)
	if dbKey == "" {
		return
	}

	Client.Del(ctx, dbKey, utils.AdminKey(dbKey))
	c.JSON(http.StatusOK, gin.H{"status": "ok", "message": "Deleted key: " + dbKey})
	utils.ValueEventServer.Close(dbKey)
}

func SetView(c *gin.Context) {
	if value, ok := valueParam(c, "value must be a number"); ok {
		set(c, value)
	}
}

func ResetView(c *gin.Context) {
	set(c, 0)
}

func set(c *gin.Context, value int) {
	dbKey := utils.CounterKey(c)
	if dbKey == "" {
		return
	}

	exists, err := Client.SetXX(ctx, dbKey, value, utils.BaseTTLPeriod).Result()
	if err != nil {
		utils.Fail(c, http.StatusInternalServerError, "Failed to set data. Try again later.")
		return
	}

	if !exists {
		utils.Fail(c, http.StatusConflict, "Key does not exist, please use a different key.")
		return
	}

	utils.ValueEventServer.Send(dbKey, value)
	c.JSON(http.StatusOK, gin.H{"value": value})
}

func UpdateByView(c *gin.Context) {
	change, ok := valueParam(c, "value must be a number, this means no floats.")
	if !ok {
		return
	}

	if change == 0 {
		utils.Fail(c, http.StatusBadRequest,
			"changing value by 0 does nothing, please provide a non-zero value in the fmt of ?value=NEW_VALUE")
		return
	}

	dbKey := utils.CounterKey(c)
	if dbKey == "" {
		return
	}

	value, err := utils.IncrByIfExists.Run(ctx, Client, []string{dbKey}, change).Int()
	if errors.Is(err, redis.Nil) {
		utils.Fail(c, http.StatusConflict, "Key does not exist, please first create it using /create.")
		return
	}

	if err != nil {
		utils.Fail(c, http.StatusInternalServerError, "Failed to set data. Try again later.")
		return
	}

	utils.ValueEventServer.Send(dbKey, value)
	c.JSON(http.StatusOK, gin.H{"value": value})
}

// valueParam returns ?value= as a number. If it isn't one, it answers the
// request itself and returns false.
func valueParam(c *gin.Context, notANumber string) (int, bool) {
	raw := c.Query("value")
	if raw == "" {
		utils.Fail(c, http.StatusBadRequest,
			"value is required, please provide a number in the fmt of ?value=NEW_VALUE")
		return 0, false
	}

	value, err := strconv.Atoi(raw)
	if err != nil {
		utils.Fail(c, http.StatusBadRequest, notANumber)
		return 0, false
	}

	return value, true
}

func StatsView(c *gin.Context) {
	pipe := Client.Pipeline()
	info := pipe.Info(ctx)
	total := pipe.Get(ctx, "stats:Total")
	hits := pipe.Get(ctx, "stats:hit")
	gets := pipe.Get(ctx, "stats:get")
	creates := pipe.Get(ctx, "stats:create")

	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		utils.Fail(c, http.StatusInternalServerError, "Failed to get stats. Try again later.")
		return
	}

	// A count that was never saved is missing, and reads as 0.
	count := func(cmd *redis.StringCmd) int {
		n, _ := cmd.Int()
		return n
	}
	c.JSON(http.StatusOK, gin.H{
		"version":                     Version,
		"uptime":                      time.Since(StartTime).String(),
		"db_uptime":                   infoField(info.Val(), "uptime_in_seconds"),
		"db_version":                  infoField(info.Val(), "redis_version"),
		"expired_keys__since_restart": infoField(info.Val(), "expired_keys"),
		"key_misses__since_restart":   infoField(info.Val(), "keyspace_misses"),
		"commands": gin.H{
			"total":  count(total),
			"get":    count(gets),
			"hit":    count(hits),
			"create": count(creates),
		},
		"total_keys": count(creates) + count(hits)/60, // 60 hits per key (average taken from the first 6m requests) ~ Json
		"shard":      Shard,
	})
}

// infoField finds one "name:value" line in the reply to Redis's INFO.
func infoField(info, name string) string {
	_, rest, _ := strings.Cut(info, "\r\n"+name+":")
	value, _, _ := strings.Cut(rest, "\r\n")

	return value
}
