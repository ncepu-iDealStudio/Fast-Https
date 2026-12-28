package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// CollectOptions 控制一次上下文采集。Run 为空时用 exec.Command。
type CollectOptions struct {
	MonitorDir string
	Binary     string
	RuntimeURL string
	Run        cmdRunner
	Now        time.Time
	Ctx        context.Context
}

type contextDoc struct {
	Observation json.RawMessage            `json:"monitor_observation,omitempty"`
	RuntimeURL  string                     `json:"runtime_url,omitempty"`
	Runtime     json.RawMessage            `json:"runtime"`
	Commands    map[string]json.RawMessage `json:"commands"`
	Warnings    []string                   `json:"warnings"`
}

// CollectPending 给还没有上下文的 PENDING / COLLECTING 任务写 context_json。
// 单项失败记入 warnings，不把任务标成失败；上下文被取消时中止采集，不落盘残缺结果。
func CollectPending(stateDir string, opt CollectOptions) (int, error) {
	st, err := OpenStore(stateDir)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	return collectPendingStore(st, opt)
}

func collectPendingStore(st *Store, opt CollectOptions) (int, error) {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	ids, err := st.tasksWithoutContext()
	if err != nil {
		return 0, err
	}
	n := 0
	var raw []byte
	for _, id := range ids {
		ctx := opt.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if err := ctx.Err(); err != nil {
			return n, err
		}
		// 同批积压任务共享采集时刻，避免为每条记录重复执行整套 CLI。
		if raw == nil {
			doc, berr := buildContextChecked(ctx, opt)
			if berr != nil {
				return n, berr
			}
			raw, err = json.Marshal(doc)
		}
		if err != nil {
			return n, err
		}
		if err := st.saveContextCtx(ctx, id, string(raw), opt.Now); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func buildContext(ctx context.Context, opt CollectOptions) contextDoc {
	doc, _ := buildContextChecked(ctx, opt)
	return doc
}

func buildContextChecked(ctx context.Context, opt CollectOptions) (contextDoc, error) {
	doc := contextDoc{
		RuntimeURL: opt.RuntimeURL,
		Commands:   map[string]json.RawMessage{},
		Warnings:   []string{},
	}
	if err := ctx.Err(); err != nil {
		return doc, err
	}
	if opt.MonitorDir != "" {
		raw, _, _ := readObservation(opt.MonitorDir)
		doc.Observation = raw
	}
	snap, err := fetchRuntime(ctx, opt.RuntimeURL)
	if err != nil {
		if ctx.Err() != nil {
			return doc, ctx.Err()
		}
		doc.Runtime = json.RawMessage(`"unavailable"`)
		doc.Warnings = append(doc.Warnings, "runtime: "+err.Error())
	} else {
		doc.Runtime = snap
	}
	// 生产路径（opt.Run == nil）使用有界并发执行只读子进程命令，显著缩短采集耗时；
	// 注入自定义回调时按顺序执行，避免调用方/测试提供的非并发安全回调产生竞态。
	if opt.Run != nil {
		for _, args := range allowedCLI {
			if err := ctx.Err(); err != nil {
				return doc, err
			}
			key := strings.Join(args, " ")
			body, err := runAllowed(ctx, opt.Run, opt.Binary, args)
			if err != nil {
				if ctx.Err() != nil {
					return doc, ctx.Err()
				}
				doc.Warnings = append(doc.Warnings, key+": "+err.Error())
				continue
			}
			doc.Commands[key] = body
		}
		return doc, ctx.Err()
	}

	const maxCLIWorkers = 4
	type cliRes struct {
		key  string
		body json.RawMessage
		err  error
	}
	results := make([]cliRes, len(allowedCLI))
	sem := make(chan struct{}, maxCLIWorkers)
	var wg sync.WaitGroup
	for i, args := range allowedCLI {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(idx int, a []string) {
			defer wg.Done()
			key := strings.Join(a, " ")
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = cliRes{key: key, err: ctx.Err()}
				return
			}
			body, err := runAllowed(ctx, opt.Run, opt.Binary, a)
			results[idx] = cliRes{key: key, body: body, err: err}
		}(i, args)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return doc, err
	}
	for _, r := range results {
		if r.key == "" {
			continue
		}
		if r.err != nil {
			doc.Warnings = append(doc.Warnings, r.key+": "+r.err.Error())
			continue
		}
		doc.Commands[r.key] = r.body
	}
	return doc, ctx.Err()
}
