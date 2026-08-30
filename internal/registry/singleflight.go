package registry

import "sync"

// call 表示一个正在进行的调用。
type call struct {
	wg  sync.WaitGroup
	err error
}

// singleflightGroup 提供极简的「同一 key 并发时只执行一次」合并能力，
// 用于合并并发的相同 digest 回源请求，避免缓存填充期间对上游重复拉取。
// 实现零依赖，仅依赖标准库 sync。
type singleflightGroup struct {
	mu    sync.Mutex
	calls map[string]*call
}

func newSingleflightGroup() *singleflightGroup {
	return &singleflightGroup{calls: make(map[string]*call)}
}

// Do 确保同一 key 的 fn 在并发调用时只执行一次：第一个到达的调用者执行 fn，
// 其余调用者阻塞等待同一结果。返回 fn 的错误（所有调用方共享）。
// fn 内部通常借助闭包区分「领导者」（实际执行者）与「等待者」。
func (g *singleflightGroup) Do(key string, fn func() error) error {
	g.mu.Lock()
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.err
	}
	c := &call{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	c.err = fn()
	c.wg.Done()

	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()
	return c.err
}
