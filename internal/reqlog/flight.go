package reqlog

import (
	"sort"
	"strings"
)

// Timing 是一次请求的实测分段。网关准备含鉴权、读入和选号；slot_wait 是其中的子集。
// 上游等待含所有尝试，headers 是其中等待响应头的部分。未收到有效帧时不填生成耗时。
type Timing struct {
	GatewayMs    int64  `json:"gateway_ms"`
	SlotWaitMs   int64  `json:"slot_wait_ms"`
	UpstreamMs   int64  `json:"upstream_ms"`
	HeadersMs    int64  `json:"headers_ms"`
	GenerationMs *int64 `json:"generation_ms,omitempty"`
}

type Flight struct {
	Current int64 `json:"in_flight"`
	Peak    int64 `json:"in_flight_peak"`
}

type ModelFlight struct {
	Model string `json:"model"`
	Flight
}

// Inference 只统计已通过鉴权与模型准入的推理，区别于入口 HTTP 请求数。
type Inference struct {
	Flight
	Waiting    int64 `json:"waiting_first_frame"`
	Generating int64 `json:"generating"`
}

// ModelLease 的状态与计数同锁更新；无需存储活动请求列表、请求体或令牌值。
type ModelLease struct {
	r      *Recorder
	model  *Flight
	global bool
	phase  string
}

// StartModel 按请求模型统计一次，重试和换号不重复加一。来自请求的键限制长度与基数，
// 额外模型合入 other 而不是让匿名输入无限扩张进程内存。仅保存全局密钥计数，不传密钥。
func (r *Recorder) StartModel(model string, global bool) *ModelLease {
	if r == nil {
		return nil
	}
	const other = "(other)"
	if len(model) == 0 || len(model) > 160 || strings.ContainsAny(model, "\n\r\t") {
		model = other
	}
	r.mu.Lock()
	if r.models == nil {
		r.models = make(map[string]*Flight)
	}
	if len(r.models) >= 256 && r.models[model] == nil {
		model = other
	}
	f := r.models[model]
	if f == nil {
		f = &Flight{}
		r.models[model] = f
	}
	f.Current++
	f.Peak = max(f.Peak, f.Current)
	r.inference.Current++
	r.inference.Peak = max(r.inference.Peak, r.inference.Current)
	if global {
		r.globalKey.Current++
		r.globalKey.Peak = max(r.globalKey.Peak, r.globalKey.Current)
	}
	r.mu.Unlock()
	return &ModelLease{r: r, model: f, global: global}
}

func (l *ModelLease) Waiting()    { l.move("waiting") }
func (l *ModelLease) FirstFrame() { l.move("generating") }
func (l *ModelLease) EndAttempt() { l.move("") }
func (l *ModelLease) Release()    { l.move("done") }

func (l *ModelLease) move(phase string) {
	if l == nil {
		return
	}
	r := l.r
	r.mu.Lock()
	defer r.mu.Unlock()
	if l.phase == "done" || phase == l.phase {
		return
	}
	switch l.phase {
	case "waiting":
		r.inference.Waiting--
	case "generating":
		r.inference.Generating--
	}
	switch phase {
	case "waiting":
		r.inference.Waiting++
	case "generating":
		r.inference.Generating++
	case "done":
		r.inference.Current--
		l.model.Current--
		if l.global {
			r.globalKey.Current--
		}
	}
	l.phase = phase
}

func (r *Recorder) modelFlightsLocked() []ModelFlight {
	rows := make([]ModelFlight, 0, len(r.models))
	for name, f := range r.models {
		rows = append(rows, ModelFlight{Model: name, Flight: *f})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Current != rows[j].Current {
			return rows[i].Current > rows[j].Current
		}
		if rows[i].Peak != rows[j].Peak {
			return rows[i].Peak > rows[j].Peak
		}
		return rows[i].Model < rows[j].Model
	})
	return rows
}
