package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"

	"shmorby/internal/redact"
)

type responsesRequest struct {
	Model           string               `json:"model"`
	Instructions    string               `json:"instructions,omitempty"`
	Input           []responsesInputItem `json:"input"`
	Tools           []responsesTool      `json:"tools,omitempty"`
	MaxOutputTokens int                  `json:"max_output_tokens,omitempty"`
	Reasoning       *responsesReasoning  `json:"reasoning,omitempty"`
	Stream          bool                 `json:"stream,omitempty"`
	Store           bool                 `json:"store"`
}

type responsesInputItem struct {
	Type      string `json:"type,omitempty"`
	Role      string `json:"role,omitempty"`
	Content   any    `json:"content,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Output    string `json:"output,omitempty"`
}

type responsesContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

type responsesTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters"`
	Strict      bool   `json:"strict"`
}

type responsesReasoning struct {
	Effort string `json:"effort"`
}

type responsesAPIResponse struct {
	ID                string                `json:"id"`
	Status            string                `json:"status"`
	IncompleteDetails *responsesIncomplete  `json:"incomplete_details,omitempty"`
	Output            []responsesOutputItem `json:"output"`
	Usage             *responsesUsage       `json:"usage,omitempty"`
	Error             *responsesAPIError    `json:"error,omitempty"`
}

type responsesIncomplete struct {
	Reason string `json:"reason"`
}

type responsesOutputItem struct {
	ID        string                   `json:"id"`
	Type      string                   `json:"type"`
	Role      string                   `json:"role,omitempty"`
	CallID    string                   `json:"call_id,omitempty"`
	Name      string                   `json:"name,omitempty"`
	Arguments string                   `json:"arguments,omitempty"`
	Content   []responsesOutputContent `json:"content,omitempty"`
}

type responsesOutputContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type responsesUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type responsesAPIError struct {
	Message string `json:"message"`
}

// Maps an internal chat request to the Responses API format.
func buildResponsesRequest(
	req ChatRequest, stream bool, effort string,
) responsesRequest {
	body := responsesRequest{
		Model:        req.Model,
		Instructions: req.System,
		Input:        buildResponsesInput(req.Messages),
		Tools:        buildResponsesTools(capOpenAITools(req.Tools)),
		Stream:       stream,
		Store:        false,
	}

	if req.MaxTokens > 0 {
		body.MaxOutputTokens = req.MaxTokens
	}

	if effort != "" {
		body.Reasoning = &responsesReasoning{Effort: effort}
	}

	return body
}

// Converts chat history to Responses input items.
func buildResponsesInput(messages []Message) []responsesInputItem {
	input := make([]responsesInputItem, 0, len(messages))
	for _, msg := range messages {
		if msg.Role == "tool" {
			input = append(input, responsesInputItem{
				Type:   "function_call_output",
				CallID: msg.ToolCallID,
				Output: msg.Content,
			})
			continue
		}
		if len(msg.Images) > 0 && msg.Role == "user" {
			parts := make([]responsesContentPart, 0, len(msg.Images)+1)
			if msg.Content != "" {
				parts = append(parts, responsesContentPart{
					Type: "input_text",
					Text: msg.Content,
				})
			}
			for _, img := range msg.Images {
				parts = append(parts, responsesContentPart{
					Type: "input_image",
					ImageURL: fmt.Sprintf(
						"data:%s;base64,%s", img.MediaType,
						base64.StdEncoding.EncodeToString(img.Data),
					),
				})
			}
			input = append(input, responsesInputItem{
				Role:    msg.Role,
				Content: parts,
			})
			continue
		}
		if msg.Content != "" {
			content := any(msg.Content)
			if msg.Role == "user" {
				content = []responsesContentPart{{
					Type: "input_text", Text: msg.Content,
				}}
			} else if msg.Role == "assistant" {
				content = []responsesContentPart{{
					Type: "output_text", Text: msg.Content,
				}}
			}
			input = append(input, responsesInputItem{
				Role: msg.Role, Content: content,
			})
		}
		for _, call := range msg.ToolCalls {
			input = append(input, responsesInputItem{
				Type:      "function_call",
				CallID:    call.ID,
				Name:      call.Name,
				Arguments: call.Args,
			})
		}
	}

	return input
}

// Converts tool definitions to the flat Responses API format.
func buildResponsesTools(tools []ToolDef) []responsesTool {
	if len(tools) == 0 {

		return nil
	}
	out := make([]responsesTool, len(tools))
	for i, tool := range tools {
		out[i] = responsesTool{
			Type:        "function",
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  tool.Parameters,
			Strict:      false,
		}
	}

	return out
}

// Maps a completed Responses result to the internal response type.
func parseResponsesResponse(
	resp responsesAPIResponse, provider string,
) (ChatResponse, error) {
	if resp.Status == "failed" {
		if resp.Error != nil && resp.Error.Message != "" {

			return ChatResponse{}, fmt.Errorf(
				"%s responses: %s", provider, resp.Error.Message,
			)
		}

		return ChatResponse{}, fmt.Errorf(
			"%s responses: request failed", provider,
		)
	}

	if resp.Status == "incomplete" {
		reason := ""
		if resp.IncompleteDetails != nil {
			reason = resp.IncompleteDetails.Reason
		}
		if reason != "max_output_tokens" {

			return ChatResponse{}, fmt.Errorf(
				"%s responses: response incomplete (%s)",
				provider, reason,
			)
		}
	}

	cr := ChatResponse{
		ID: resp.ID,
		Message: Message{
			Role: "assistant",
		},
	}
	for _, item := range resp.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" {
					cr.Message.Content += part.Text
				}
			}
		case "function_call":
			if !json.Valid([]byte(item.Arguments)) {

				return ChatResponse{}, fmt.Errorf(
					"%s responses: invalid tool call arguments for %q",
					provider, item.Name,
				)
			}
			cr.ToolCalls = append(cr.ToolCalls, ToolCall{
				ID: item.CallID, Name: item.Name, Args: item.Arguments,
			})
		}
	}
	cr.Message.ToolCalls = cr.ToolCalls

	if len(cr.ToolCalls) > 0 {
		cr.FinishReason = "tool_calls"
	} else if resp.Status == "incomplete" {
		cr.FinishReason = "length"
	} else {
		cr.FinishReason = "stop"
	}

	if resp.Usage != nil {
		cr.Usage = Usage{
			PromptTokens:     resp.Usage.InputTokens,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      resp.Usage.TotalTokens,
		}
	}

	return cr, nil
}

// Sends a non-streaming request through the Responses API.
func (p *openaiProvider) responsesChat(
	ctx context.Context, req ChatRequest,
) (ChatResponse, error) {
	return doResponsesChat(
		ctx, p.client, req.Model, req,
		openAIReasoningEffort(p.cfg, req.Model),
	)
}

// Starts a streamed request through the Responses API.
func (p *openaiProvider) responsesChatStream(
	ctx context.Context, req ChatRequest,
) (<-chan StreamEvent, error) {
	return doResponsesChatStream(
		ctx, p.client, req.Model, req,
		openAIReasoningEffort(p.cfg, req.Model),
	)
}

// Sends a non-streaming Responses request using the supplied client.
func doResponsesChat(
	ctx context.Context,
	client *openAIClient,
	model string,
	req ChatRequest,
	effort string,
) (ChatResponse, error) {
	req.Model = model
	body := buildResponsesRequest(req, false, effort)

	var resp responsesAPIResponse
	if err := client.doJSON(
		ctx, openAITransportResponses, model, body, &resp,
	); err != nil {

		return ChatResponse{}, err
	}

	return parseResponsesResponse(resp, client.platform.name)
}

// Starts a streamed Responses request using the supplied client.
func doResponsesChatStream(
	ctx context.Context,
	client *openAIClient,
	model string,
	req ChatRequest,
	effort string,
) (<-chan StreamEvent, error) {
	req.Model = model
	body := buildResponsesRequest(req, true, effort)

	httpResp, err := client.postStream(
		ctx, openAITransportResponses, model, body,
	)
	if err != nil {
		return nil, err
	}

	events := make(chan StreamEvent)
	go readResponsesStream(
		ctx, httpResp.Body, events, client.platform.name,
	)

	return events, nil
}

// Reads Responses SSE messages and emits internal stream events.
func readResponsesStream(
	ctx context.Context,
	body io.ReadCloser,
	events chan<- StreamEvent,
	provider string,
) {
	defer close(events)
	states := make(map[string]responsesOutputItem)
	emitted := make(map[string]bool)
	err := scanSSE(ctx, body, func(eventType, data string) bool {
		if data == "[DONE]" {
			sendResponsesEvent(ctx, events, StreamEvent{
				Type: "done", Done: true,
			})

			return false
		}

		return handleResponsesStreamEvent(
			ctx, events, provider, eventType, []byte(data),
			states, emitted,
		)
	})
	if err != nil {
		sendResponsesEvent(ctx, events, StreamEvent{
			Type:  "error",
			Delta: fmt.Sprintf("stream read error: %v", err),
		})
	}
}

// Translates a Responses event into internal stream events.
func handleResponsesStreamEvent(
	ctx context.Context,
	events chan<- StreamEvent,
	provider string,
	eventType string,
	data []byte,
	states map[string]responsesOutputItem,
	emitted map[string]bool,
) bool {
	var event struct {
		Type      string                `json:"type"`
		Delta     string                `json:"delta"`
		Message   string                `json:"message"`
		ItemID    string                `json:"item_id"`
		Arguments string                `json:"arguments"`
		Item      *responsesOutputItem  `json:"item"`
		Response  *responsesAPIResponse `json:"response"`
		Error     *responsesAPIError    `json:"error"`
	}

	if err := json.Unmarshal(data, &event); err != nil {
		sendResponsesEvent(ctx, events, StreamEvent{
			Type: "error", Delta: fmt.Sprintf("parse error: %v", err),
		})

		return false
	}

	if event.Type != "" {
		eventType = event.Type
	}
	switch eventType {
	case "response.output_text.delta":

		return sendResponsesEvent(ctx, events, StreamEvent{
			Type: "text", Delta: event.Delta,
		})
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":

		return sendResponsesEvent(ctx, events, StreamEvent{
			Type: "reasoning", Delta: event.Delta,
		})
	case "response.output_item.added":
		if event.Item != nil && event.Item.ID != "" {
			states[event.Item.ID] = *event.Item
		}
	case "response.function_call_arguments.done":
		item := states[event.ItemID]
		item.ID = event.ItemID
		item.Arguments = event.Arguments
		states[event.ItemID] = item
	case "response.output_item.done":
		if event.Item != nil && event.Item.Type == "function_call" {
			item := *event.Item
			if previous, ok := states[item.ID]; ok {
				if item.Arguments == "" {
					item.Arguments = previous.Arguments
				}
				if item.CallID == "" {
					item.CallID = previous.CallID
				}
				if item.Name == "" {
					item.Name = previous.Name
				}
			}
			if !emitResponsesToolCall(ctx, events, provider, item, emitted) {

				return false
			}
		}
	case "response.completed", "response.incomplete":
		if eventType == "response.incomplete" {
			reason := ""
			if event.Response != nil &&
				event.Response.IncompleteDetails != nil {
				reason = event.Response.IncompleteDetails.Reason
			}
			if reason != "max_output_tokens" {
				message := fmt.Sprintf(
					"%s responses: response incomplete (%s)",
					provider, reason,
				)
				sendResponsesEvent(ctx, events, StreamEvent{
					Type: "error", Delta: message,
				})

				return false
			}
		}
		if event.Response != nil {
			for _, item := range event.Response.Output {
				if item.Type == "function_call" &&
					!emitResponsesToolCall(ctx, events, provider, item, emitted) {

					return false
				}
			}
			if event.Response.Usage != nil {
				usage := Usage{
					PromptTokens:     event.Response.Usage.InputTokens,
					CompletionTokens: event.Response.Usage.OutputTokens,
					TotalTokens:      event.Response.Usage.TotalTokens,
				}
				b, _ := json.Marshal(usage)
				if !sendResponsesEvent(ctx, events, StreamEvent{
					Type: "usage", Content: string(b),
				}) {

					return false
				}
			}
		}

		sendResponsesEvent(ctx, events, StreamEvent{
			Type: "done", Done: true,
		})

		return false
	case "response.failed", "error":
		message := "request failed"
		if event.Message != "" {
			message = event.Message
		} else if event.Error != nil && event.Error.Message != "" {
			message = event.Error.Message
		} else if event.Response != nil && event.Response.Error != nil {
			message = event.Response.Error.Message
		}
		sendResponsesEvent(ctx, events, StreamEvent{
			Type: "error", Delta: redact.SecretString(message),
		})

		return false
	}

	return true
}

// Emits a function call unless it has already been sent.
func emitResponsesToolCall(
	ctx context.Context,
	events chan<- StreamEvent,
	provider string,
	item responsesOutputItem,
	emitted map[string]bool,
) bool {
	key := item.ID
	if key == "" {
		key = item.CallID
	}

	if emitted[key] {

		return true
	}

	if !json.Valid([]byte(item.Arguments)) {
		sendResponsesEvent(ctx, events, StreamEvent{
			Type: "error",
			Delta: fmt.Sprintf(
				"%s responses: invalid tool call arguments for %q",
				provider, item.Name,
			),
		})

		return false
	}
	emitted[key] = true

	return sendResponsesEvent(ctx, events, StreamEvent{
		Type: "tool-call", ToolID: item.CallID,
		Tool: item.Name, Content: item.Arguments,
	})
}

// Sends an event unless the stream context is cancelled.
func sendResponsesEvent(
	ctx context.Context,
	events chan<- StreamEvent,
	event StreamEvent,
) bool {
	select {
	case events <- event:

		return true
	case <-ctx.Done():

		return false
	}
}
