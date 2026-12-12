package llm

import (
	"context"
	"fmt"
	"time"
)

// retryLoop 执行一次「请求 + 消费流」，按 policy 重试。
//
// 语义很直白：最多尝试 1+MaxRetries 次；每次失败后睡 Interval（0 就不睡）；
// 不可重试的错误（参数错、鉴权失败等 4xx）立刻返回，不浪费用户额度。
//
// ctx 是**硬边界**：上层给了 6 分钟、或者用户按了停止，重试就必须立刻结束，
// 而不是继续把 1+MaxRetries 次尝试全部跑完。之前没有这个判断，
// 配上 max_retries=200 就是「看起来永远在跑」。
//
// 注意：流式请求重试时上游会重新开始生成，已经 emit 出去的 token 无法撤回，
// 所以重试只对「还没吐出任何内容」的失败真正安全。打开流之后的截断错误，
// 仍然重试——宁可让模型重说一遍，也不要给用户一个半句话的回答。
func retryLoop(ctx context.Context, policy RetryPolicy, do func() (*Response, error)) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	attempts := 1 + maxInt(policy.MaxRetries, 0)
	var lastErr error
	tried := 0
	for i := 0; i < attempts; i++ {
		if err := ctx.Err(); err != nil {
			if tried == 0 {
				return nil, err
			}
			return nil, fmt.Errorf("%w（已尝试 %d 次后取消）", err, tried)
		}
		if i > 0 {
			if d := policy.Backoff(i); d > 0 {
				// 等待也要能被取消，否则用户点了停止还得等完这一次长间隔。
				select {
				case <-ctx.Done():
					return nil, fmt.Errorf("%w（已尝试 %d 次后取消）", ctx.Err(), tried)
				case <-time.After(d):
				}
			}
		}
		tried++
		resp, err := do()
		if err == nil {
			return resp, nil
		}
		lastErr = err
		// 上游返回的错误如果就是 ctx 被取消/超时，没有重试的意义。
		if ctxErr := ctx.Err(); ctxErr != nil {
			if tried == 1 {
				return nil, ctxErr
			}
			return nil, fmt.Errorf("%w（已尝试 %d 次后取消）", ctxErr, tried)
		}
		if !policy.ShouldRetry(err) {
			return nil, err
		}
	}
	if tried <= 1 {
		return nil, lastErr
	}
	return nil, fmt.Errorf("%w（已按配置重试 %d 次）", lastErr, tried-1)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
