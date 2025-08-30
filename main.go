package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"
)

var ctx = context.Background()

type ServerState struct {
	RedisCtx       *redis.Client
	MaxCapacity    int
	SecondPerToken int
}

type RequestBody struct {
	UserID int `json:"userId"`
}

func (s *ServerState) check_token(user_id int) bool {
	key := fmt.Sprintf("user:%d", user_id)
	luaScript := `
		local key = KEYS[1]
		local max_capacity = tonumber(ARGV[1])
		local second_per_token = tonumber(ARGV[2])
		local current_time = tonumber(ARGV[3])

		-- Check if user exists
		local user_data = redis.call('HMGET', key, 'tokens', 'last_access')
		local tokens = tonumber(user_data[1])
		local last_access = tonumber(user_data[2])

		-- If user doesn't exist, create new user
		if tokens == nil then
			-- Add user with MaxCapacity - 1 tokens (consuming 1 for this request)
			redis.call('HMSET', key, 'tokens', max_capacity - 1, 'last_access', current_time)
			redis.call('EXPIRE', key, 3600) -- Expire after 1 hour of inactivity
			return 1 -- true
		end

		-- Calculate time elapsed and tokens to refill
		local time_elapsed = current_time - last_access
		local tokens_to_add = math.floor(time_elapsed / second_per_token)

		-- Refill tokens up to max capacity
		tokens = math.min(max_capacity, tokens + tokens_to_add)

		-- Check if user can get another token
		if tokens >= 1 then
			-- User can get token, consume 1
			tokens = tokens - 1
			redis.call('HMSET', key, 'tokens', tokens, 'last_access', current_time)
			redis.call('EXPIRE', key, 3600)
			return 1 -- true
		else
			-- User can't get token
			redis.call('HMSET', key, 'tokens', tokens, 'last_access', current_time)
			redis.call('EXPIRE', key, 3600)
			return 0 -- false
		end
	`

	current_time := time.Now().Unix()
	result, err := s.RedisCtx.Eval(ctx, luaScript, []string{key}, s.MaxCapacity, s.SecondPerToken, current_time).Result()
	if err != nil {
		log.Printf("Error executing token check for user %d: %v", user_id, err)
		return false
	}
	return result.(int64) == 1
}

func (s *ServerState) HandleAccess(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not Allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload RequestBody
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "Invalid body", http.StatusBadRequest)
		return
	}

	if !s.check_token(payload.UserID) {
		log.Printf("Rate limit exceeded for user %d", payload.UserID)
		w.WriteHeader(http.StatusTooManyRequests)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"error": "Rate limit exceeded. Please try again later.",
		})
		return
	}

	log.Printf("Request allowed for user %d", payload.UserID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "success",
		"message": "Request processed successfully",
	})
}

func main() {
	godotenv.Load()
	password := os.Getenv("password")
	if password == "" {
		log.Println("Set env for password")
		return
	}

	client := redis.NewClient(&redis.Options{
		Addr:     "localhost:6379",
		Password: password,
		DB:       0,
	})

	pong, err := client.Ping(ctx).Result()
	if err != nil {
		log.Fatalf("Could not connect to Redis: %v", err)
		return
	}
	log.Println("Redis connection successful:", pong)

	ServerState := ServerState{
		RedisCtx:       client,
		MaxCapacity:    2,
		SecondPerToken: 1,
	}

	server := http.NewServeMux()
	server.HandleFunc("/access", ServerState.HandleAccess)

	log.Printf("Server running on :3000 with MaxCapacity: %d, SecondPerToken: %d",
		ServerState.MaxCapacity, ServerState.SecondPerToken)

	if err := http.ListenAndServe(":3000", server); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
