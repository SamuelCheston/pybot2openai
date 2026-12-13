package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	swagger "github.com/swaggo/files/v2"
)

type generate func(context.Context, turn) (turnResult, error)

func fail(c *gin.Context, status int, code string, param any, message string) {
	kind := "invalid_request_error"
	if status >= 500 {
		kind = "server_error"
	}
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"message": message, "type": kind, "param": param, "code": code}})
}

func unknownModel(c *gin.Context) {
	fail(c, 404, "model_not_found", "model", "Unknown model. Use pybot, pybot-thinking or pybot-deep-thinking.")
}

func router(reply generate, allowedHosts ...string) *gin.Engine {
	return routerWithExperiment(reply, nil, allowedHosts...)
}

func routerWithExperiment(reply generate, experiment generateExperiment, allowedHosts ...string) *gin.Engine {
	return routerWithHybrid(reply, experiment, nil, allowedHosts...)
}

func routerWithHybrid(reply generate, experiment generateExperiment, hybrid generateHybrid, allowedHosts ...string) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.CustomRecovery(func(c *gin.Context, _ any) { fail(c, 500, "server_error", nil, "Internal server error.") }))
	r.Use(func(c *gin.Context) {
		host, _, err := net.SplitHostPort(c.Request.Host)
		if err != nil {
			host = c.Request.Host
		}
		host = strings.ToLower(host)
		if host != "127.0.0.1" && host != "localhost" && !slices.Contains(allowedHosts, host) {
			fail(c, 400, "invalid_host", nil, "Invalid host.")
		}
	})
	r.HandleMethodNotAllowed = true
	r.NoRoute(func(c *gin.Context) { fail(c, 404, "not_found", nil, "Unknown endpoint.") })
	r.NoMethod(func(c *gin.Context) { fail(c, 405, "method_not_allowed", nil, "Method not allowed.") })
	model := func(id string) gin.H {
		return gin.H{"id": id, "object": "model", "owned_by": "huggingface", "created": 1794827249}
	}
	r.GET("/v1/models", func(c *gin.Context) {
		c.JSON(200, gin.H{"object": "list", "data": []gin.H{model("pybot"), model("pybot-thinking"), model("pybot-deep-thinking")}})
	})
	r.GET("/v1/models/:id", func(c *gin.Context) {
		id := c.Param("id")
		if experimentRounds(id) == 0 {
			unknownModel(c)
			return
		}
		c.JSON(200, model(id))
	})
	r.POST("/v1/chat/completions", func(c *gin.Context) { chat(c, reply, experiment, hybrid) })
	r.StaticFS("/swagger", http.FS(swagger.FS))
	r.GET("/docs", func(c *gin.Context) {
		c.Data(200, "text/html; charset=utf-8", []byte(`<!DOCTYPE html><title>PyBot API</title>
<link rel="stylesheet" href="/swagger/swagger-ui.css"><div id="api"></div>
<script src="/swagger/swagger-ui-bundle.js"></script>
<script>SwaggerUIBundle({url:'/openapi.json',dom_id:'#api',validatorUrl:null})</script>`))
	})
	r.GET("/openapi.json", func(c *gin.Context) { c.Data(200, "application/json", openAPI) })
	return r
}

func chat(c *gin.Context, reply generate, experiment generateExperiment, hybrid generateHybrid) {
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20))
	if err != nil {
		fail(c, 400, "invalid_request", nil, "Cannot read request body (limit 2 MiB).")
		return
	}
	req, err := parse(data)
	if err != nil {
		fail(c, 400, "invalid_value", nil, err.Error())
		return
	}
	if experimentRounds(req.Model) == 0 {
		unknownModel(c)
		return
	}
	input, prompt, err := req.conversation()
	if err != nil {
		fail(c, 400, "invalid_value", "messages", err.Error())
		return
	}
	if req.Experiment != nil {
		if experiment == nil {
			fail(c, 503, "unavailable", nil, "PyBot experiment is unavailable.")
			return
		}
		chatExperiment(c, req, input, prompt, experiment)
		return
	}
	if req.PyBotMode != "" {
		if hybrid == nil {
			fail(c, 503, "unavailable", nil, "PyBot hybrid routing is unavailable.")
			return
		}
		chatHybrid(c, req, input, prompt, hybrid)
		return
	}
	if req.Model != "pybot" {
		fail(c, 400, "invalid_value", "pybot_experiment", "Thinking models require pybot_experiment.")
		return
	}
	input.FAQ = true
	replyResult, err := reply(c.Request.Context(), input)
	var call gin.H
	var text, reason string
	var count int
	if err == nil && replyResult.Module != faqModule && len(req.Tools) > 0 && req.ToolChoice != "none" {
		call = gin.H{"id": "call_" + uuid.NewString(), "type": "function", "function": gin.H{"name": escalationTool, "arguments": "{}"}}
		reason = "tool_calls"
	}
	if err != nil {
		switch {
		case errors.Is(err, errBusy):
			fail(c, 503, "overloaded", nil, err.Error())
		case errors.Is(err, context.DeadlineExceeded):
			fail(c, 504, "timeout", nil, "PyBot exceeded the time limit.")
		case errors.Is(err, context.Canceled):
			return
		default:
			log.Print(err)
			fail(c, 500, "generation_failed", nil, "PyBot generation failed.")
		}
		return
	}
	if call == nil {
		text, reason, count, err = req.truncate(replyResult.Reply)
	} else {
		count, err = codec.Count(escalationTool + "{}")
	}
	if err != nil {
		fail(c, 500, "tokenization_failed", nil, "Tokenization failed.")
		return
	}
	usage := gin.H{"prompt_tokens": prompt, "completion_tokens": count, "total_tokens": prompt + count}
	result := gin.H{"id": "chatcmpl-" + uuid.NewString(), "created": time.Now().Unix(), "model": "pybot", "object": "chat.completion", "usage": usage}
	if req.Stream {
		stream(c, result, text, reason, call, req.StreamOptions != nil && req.StreamOptions.IncludeUsage)
		return
	}
	message := gin.H{"role": "assistant", "content": text}
	if call != nil {
		message["content"] = nil
		message["tool_calls"] = []gin.H{call}
	}
	result["choices"] = []gin.H{{"index": 0, "message": message, "finish_reason": reason, "logprobs": nil}}
	c.JSON(200, result)
}

func stream(c *gin.Context, result gin.H, text, reason string, call gin.H, includeUsage bool) {
	usage := result["usage"]
	result["object"] = "chat.completion.chunk"
	if includeUsage {
		result["usage"] = nil
	} else {
		delete(result, "usage")
	}
	emit := func(data any) { c.SSEvent("", data); c.Writer.Flush() }
	delta := func(value gin.H, finish any) {
		result["choices"] = []gin.H{{"index": 0, "delta": value, "finish_reason": finish, "logprobs": nil}}
		emit(result)
	}
	delta(gin.H{"role": "assistant", "content": ""}, nil)
	if call != nil {
		call["index"] = 0
		delta(gin.H{"tool_calls": []gin.H{call}}, nil)
	}
	for runes := []rune(text); len(runes) > 0; {
		if c.Request.Context().Err() != nil {
			return
		}
		n := min(len(runes), 16)
		delta(gin.H{"content": string(runes[:n])}, nil)
		runes = runes[n:]
	}
	delta(gin.H{}, reason)
	if includeUsage {
		result["choices"] = []gin.H{}
		result["usage"] = usage
		emit(result)
	}
	emit("[DONE]")
}
