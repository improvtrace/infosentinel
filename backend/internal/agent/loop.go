// loop.go owns the step budget of the ReAct loop that collection and research share. The framework
// counts one step per node execution (the model node and the tools node), so a round of tool calling
// costs two of them. The budget is expressed in rounds here and handed to the framework as those rounds
// plus one reserved turn in which the model can only answer: a run that spends its rounds ends with a
// report instead of an error.
package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/flow/agent/react"
	"github.com/cloudwego/eino/schema"
)

// stepsPerRound is what one round of tool calling costs in the graph: the model node and the tools node.
const stepsPerRound = 2

// lastRoundPrompt is appended before the last round in which tools may be called.
const lastRoundPrompt = `(系统提示)步数预算只剩最后一轮:本轮只做最必要的一次工具调用;下一轮不要再调用工具,直接严格按输出格式交付最终报告。`

// budgetExhaustedPrompt is appended when the rounds are over: the model has to answer from what it has.
const budgetExhaustedPrompt = `(系统提示)步数预算已用尽:不要再调用任何工具,立即基于以上已获取的全部资料,严格按输出格式输出最终报告;未能核实或未完成的部分如实说明,并在报告末尾注明"本次调研因步数预算所限提前收尾"。`

// loop drives one ReAct run under a step budget.
type loop struct {
	// rounds is how many times the model may call tools before it has to answer.
	rounds int
	// model is the chat model without tools bound; it writes the answer when the run is cut short.
	model model.BaseChatModel

	mu        sync.Mutex
	msgs      []*schema.Message // the conversation as last handed to the model
	exhausted bool              // set once the model has been told that the rounds are over
}

// newLoop turns a configured step budget into a loop. steps counts the way the framework does.
func newLoop(steps int, cm model.BaseChatModel) *loop {
	return &loop{rounds: max(steps, 0) / stepsPerRound, model: cm}
}

// graphSteps is the limit handed to the framework: the rounds plus the reserved turn in which the model
// can only answer. A model that answers in that turn reaches the end of the graph; one that asks for
// tools again is stopped before they run.
func (l *loop) graphSteps() int {
	return l.rounds*stepsPerRound + 1
}

// modifier is handed to the ReAct agent. Before every model call it keeps the conversation, so that a
// run cut short can still be finished, and tells the model where it stands against the budget.
func (l *loop) modifier() react.MessageModifier {
	return func(_ context.Context, msgs []*schema.Message) []*schema.Message {
		remaining := l.rounds - toolRounds(msgs)
		l.keep(msgs, remaining <= 0)
		if remaining > 1 {
			return msgs
		}
		if remaining == 1 {
			return append(slices.Clone(msgs), &schema.Message{Role: schema.User, Content: lastRoundPrompt})
		}
		return append(slices.Clone(msgs), &schema.Message{Role: schema.User, Content: budgetExhaustedPrompt})
	}
}

// run drives the ReAct loop and makes sure it ends with an answer. When the model still asks for tools
// after its rounds ran out, the framework stops the loop; the answer is then written from the kept
// conversation by one call without tools. Every other error is returned as it is.
func (l *loop) run(ctx context.Context, ra *react.Agent, msgs []*schema.Message) (*schema.Message, error) {
	out, err := ra.Generate(ctx, msgs)
	if err == nil {
		return out, nil
	}
	if !errors.Is(err, compose.ErrExceedMaxSteps) {
		return nil, err
	}
	kept := l.conversation()
	if len(kept) == 0 {
		return nil, err
	}
	out, err = l.model.Generate(ctx,
		append(kept, &schema.Message{Role: schema.User, Content: budgetExhaustedPrompt}))
	if err != nil {
		return nil, fmt.Errorf("finish after the step budget ran out: %w", err)
	}
	return out, nil
}

// spent reports whether the answer was written after the rounds ran out.
func (l *loop) spent() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.exhausted
}

// keep records the conversation of the model call that is about to happen.
func (l *loop) keep(msgs []*schema.Message, exhausted bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = msgs
	l.exhausted = exhausted
}

// conversation returns a copy of the messages of the latest model call.
func (l *loop) conversation() []*schema.Message {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.msgs)
}

// toolRounds counts the rounds already spent: every assistant message that asked for tools is one.
func toolRounds(msgs []*schema.Message) int {
	rounds := 0
	for _, m := range msgs {
		if m != nil && m.Role == schema.Assistant && len(m.ToolCalls) > 0 {
			rounds++
		}
	}
	return rounds
}
