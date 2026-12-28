package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
)

var (
	errToolTask   = errors.New("下载目录与原任务不符，无法操作")
	errToolPause  = errors.New("下载工具当前无法暂停这项任务")
	errToolResume = errors.New("下载工具当前无法继续这项任务")
)

func (cp *offlineCP) clearHandle() {
	cp.toolTask, cp.Resume = toolTask{}, false
}

// 只操作本任务原来提交的目录。尤其是按种子哈希识别的工具，另一个实例可能也下过同一份文件。
func (cp offlineCP) sameDir(dir string) bool {
	clean := func(s string) string { return path.Clean(strings.ReplaceAll(s, "\\", "/")) }
	return dir != "" && cp.ToolDir != "" && clean(dir) == clean(cp.ToolDir)
}

// 重启或重试后等待调度时，外部下载器里可能仍有正在下载的任务。
func pauseWaiting(ctx context.Context, id int64, checkpoint string, tools OfflineTools) (string, error) {
	var cp offlineCP
	if err := json.Unmarshal([]byte(checkpoint), &cp); err != nil {
		return "", err
	}
	if cp.Handle == "" || cp.Resume {
		return checkpoint, nil
	}
	tool, localTmp, toolTmp, err := tools(cp.Tool, offline.Source{})
	if err != nil {
		return "", err
	}
	if cp.ToolDir == "" {
		if _, cp.ToolDir, err = taskDirs(id, localTmp, toolTmp); err != nil {
			return "", err
		}
	}
	if _, err := cp.pause(ctx, tool); err != nil {
		return "", err
	}
	b, err := json.Marshal(cp)
	return string(b), err
}

// pause 只有在下载器确认暂停之后才记录。工具无法暂停时不能取消或清理下载。
func (cp *offlineCP) pause(ctx context.Context, tool offline.Tool) (offline.Status, error) {
	if !cp.matches(tool) {
		return offline.Status{}, offline.ErrTaskMismatch
	}
	p, ok := tool.(offline.Pausable)
	if !ok {
		return offline.Status{}, errToolPause
	}
	st, err := tool.Status(ctx, cp.Handle)
	if err != nil {
		if _, local := tool.(offline.Restorable); local && errors.Is(err, offline.ErrNotFound) {
			// 进程已重启，内置下载尚未从磁盘恢复，此时并没有运行中的下载。
			return st, nil
		}
		return st, errToolPause
	}
	if st.Unconfirmed || st.State != offline.Waiting && st.State != offline.Downloading && st.State != offline.Paused {
		return st, errToolPause
	}
	if !cp.sameDir(st.Dir) {
		return st, errToolTask
	}
	if st.State != offline.Paused {
		if err := p.Pause(ctx, cp.Handle); err != nil {
			return st, err
		}
		// 停下来之前可能还有数据写入。最后一次统计失败时保留刚才的进度。
		if after, err := tool.Status(ctx, cp.Handle); err == nil && cp.sameDir(after.Dir) {
			st = after
			if st.State == offline.Done || st.State == offline.Seeding || st.State == offline.Failed {
				return st, errToolPause
			}
		}
	}
	cp.Endpoint = offline.EndpointID(tool)
	cp.Resume = true
	return st, nil
}

// waitTool 只在下载阶段响应暂停。失败后仍由原执行器跟进，不丢掉工具的任务号。
func (r *offlineRun) waitTool(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(3 * time.Second):
		return nil
	case c := <-r.h.PauseRequested():
		st, err := r.cp.pause(c, r.tool)
		if err != nil {
			r.h.PauseFailed(err)
			return nil
		}
		if st.Dir != "" {
			r.h.SetTotal(-1, st.Total)
			r.h.AddDone(0, st.Done-r.h.DoneBytes())
		}
		r.save()
		return task.ErrPaused
	}
}

func (r *offlineRun) restore(ctx context.Context, src offline.Source, localDir string) error {
	if local, ok := r.tool.(offline.Restorable); ok {
		if err := local.Restore(ctx, r.cp.Handle, src, localDir); err != nil {
			return err
		}
	} else {
		st, err := r.askTool(ctx)
		if err != nil {
			return err
		}
		if (r.cp.Resume || st.Dir != "") && !r.cp.sameDir(st.Dir) {
			return errToolTask
		}
		if st.Dir != "" && r.cp.Endpoint == "" {
			r.cp.Endpoint = offline.EndpointID(r.tool)
			r.save()
		}
		if r.cp.Resume && st.State != offline.Done && st.State != offline.Seeding && st.State != offline.Failed {
			p, ok := r.tool.(offline.Pausable)
			if !ok {
				return errToolResume
			}
			c, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			if err := p.Resume(c, r.cp.Handle); err != nil {
				// 控制操作的一次查无此项，不能当作连续三次核实旧任务消失。
				if errors.Is(err, offline.ErrNotFound) {
					return errToolResume
				}
				return err
			}
		}
	}
	if r.cp.Resume {
		r.cp.Resume = false
		r.save()
	}
	return nil
}
