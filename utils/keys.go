package utils

import (
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
)

// nameChars are the 64 characters that random names use. Names in URLs may
// also contain dots.
const nameChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"

// Fail answers the request with an error message.
func Fail(c *gin.Context, status int, message string) {
	c.JSON(status, struct {
		Error string `json:"error"`
	}{message})
}

// CounterKey returns the Redis key of the counter named in the URL. If the name
// isn't valid, it answers the request itself and returns "".
func CounterKey(c *gin.Context) string {
	return counterKey(c, true)
}

// UncheckedCounterKey is CounterKey without the rules on length and characters.
func UncheckedCounterKey(c *gin.Context) string {
	return counterKey(c, false)
}

func counterKey(c *gin.Context, check bool) string {
	namespace, key := NamespaceAndKey(c)
	if namespace == "" || key == "" {
		return ""
	}
	if namespace = resolve(c, namespace); namespace == "" {
		return ""
	}
	if key = resolve(c, key); key == "" {
		return ""
	}
	if check {
		if err := validate(namespace); err != nil {
			Fail(c, http.StatusBadRequest, "Invalid namespace: "+err.Error())
			return ""
		}
		if err := validate(key); err != nil {
			Fail(c, http.StatusBadRequest, "Invalid key: "+err.Error())
			return ""
		}
	}
	return "K:" + namespace + ":" + key
}

// AdminKey returns the Redis key that holds the admin token of a counter.
func AdminKey(counterKey string) string {
	return "A:" + strings.TrimPrefix(counterKey, "K:")
}

// NamespaceAndKey returns the two parts of a counter's name as they are in the
// URL. A name with only one part is a key in the namespace "default".
func NamespaceAndKey(c *gin.Context) (namespace, key string) {
	namespace = c.Param("namespace")
	key = strings.Trim(c.Param("key"), "/")
	if strings.Contains(key, "/") {
		Fail(c, http.StatusNotFound, "Route not found. Use /create/:namespace/:key or /hit/:key instead.")
		return "", ""
	}
	if key == "" {
		return "default", namespace
	}
	return namespace, key
}

// resolve replaces the reserved names :HOST: and :PATH: with the page the
// request came from. If the browser didn't say, it answers the request itself
// and returns "".
func resolve(c *gin.Context, name string) string {
	name = strings.Trim(name, "/")
	var header string
	switch name {
	case ":HOST:":
		header = "Origin"
	case ":PATH:":
		// todo: should we split and only store the actual PATH part? Changing this may break existing clients.
		header = "Referer"
	default:
		return name
	}

	url := c.GetHeader(header)
	if url == "" {
		Fail(c, http.StatusBadRequest, header+" header is required if "+name+" is used")
		return ""
	}
	if !validURL(url) {
		Fail(c, http.StatusBadRequest, "Invalid "+header+" header format")
		return ""
	}
	return url[:min(len(url), MaxLength)]
}

func validURL(url string) bool {
	return (strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")) &&
		!strings.ContainsAny(url, " \t\n\r<>\"'\\%{}")
}

func validate(name string) error {
	if len(name) < MinLength || len(name) > MaxLength {
		return errors.New("length must be between 3 and 64 characters inclusive")
	}
	if strings.Trim(name, nameChars+".") != "" { // something else is left
		return errors.New(`must match the pattern ^[A-Za-z0-9_\-.]{3,64}$`)
	}
	return nil
}

// RandomName returns a name that can't be guessed.
func RandomName(length int) string {
	name := make([]byte, length)
	_, _ = rand.Read(name) // never fails
	for i, b := range name {
		name[i] = nameChars[b%64]
	}
	return string(name)
}

func LoadEnv() {
	err := godotenv.Load()
	if errors.Is(err, os.ErrNotExist) {
		log.Println("No .env file found")
	} else if err != nil {
		log.Fatalf("Error loading .env file: %v", err)
	}
}
