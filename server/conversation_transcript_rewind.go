package server

import (
	"bufio"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// transcriptLine 是 jsonl 里的一行，只读类型与角色，用于切分轮次。
type transcriptLine struct {
	text   string
	isUser bool
}

// readTranscript 把 jsonl 读成逐行记录（保留原文，便于原样写回）。
func readTranscript(path string) ([]transcriptLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []transcriptLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 32<<20)
	for sc.Scan() {
		raw := sc.Text()
		var probe struct {
			Type    string `json:"type"`
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
		}
		isUser := false
		if err := json.Unmarshal([]byte(raw), &probe); err == nil {
			isUser = probe.Type == "message" && probe.Message.Role == "user"
		}
		out = append(out, transcriptLine{text: raw, isUser: isUser})
	}
	return out, sc.Err()
}

// writeTranscript 用临时文件 + rename 覆盖，中途失败不会留下半个文件。
//
// Windows 上目标文件仍被打开时 os.Rename 会报 Access denied，所以调用方必须
// 保证不再持有句柄（readTranscript 里的 f 已经 defer 关掉了）。
func writeTranscript(path string, lines []transcriptLine) error {
	tmp := path + ".rewind.tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	for _, l := range lines {
		if _, err := w.WriteString(l.text); err != nil {
			out.Close()
			os.Remove(tmp)
			return err
		}
		if err := w.WriteByte('\n'); err != nil {
			out.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := w.Flush(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// dropLastTurns 从 transcript 里去掉最后 dropN 轮对话（一轮 = 一条 user 及其后的
// assistant/工具调用，直到下一条 user 之前）。
//
// 为什么按"丢几轮"而不是"留几轮"：
//
//	数据库里记录的用户消息条数，未必等于 transcript 里的轮数 —— 活动表可能被
//	清理过、跨段重建过，或者早期轮次只落在 transcript 里。按数据库计数去"保留
//	N 轮"，会把本来不该动的历史一起截掉（实际踩过：183 KB 被截到 1.4 KB）。
//	撤回的语义是明确的「退掉最后这一轮」，所以直接丢最后一轮，与任何计数无关。
func dropLastTurns(path string, dropN int) (int, error) {
	if dropN <= 0 {
		return 0, nil
	}
	lines, err := readTranscript(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	// 每轮 user 消息的起始行号
	var starts []int
	for i, l := range lines {
		if l.isUser {
			starts = append(starts, i)
		}
	}
	if len(starts) < dropN {
		// transcript 里的轮数比要丢的还少 —— 不动，避免误伤
		return 0, nil
	}
	cut := starts[len(starts)-dropN]
	if cut == 0 {
		return len(lines), writeTranscript(path, nil)
	}
	removed := len(lines) - cut
	return removed, writeTranscript(path, lines[:cut])
}

// truncateConversationTranscript 撤掉独立对话 transcript 的最后轮次。
//
// agent/chat.go 每次对话都 opts.Transcript = c.tx 且 Resume(sessionID)，从
// <data>/transcripts/conv-<id>.jsonl 恢复历史。只删数据库不截这个文件的话，
// 下一次发言 SDK 会把被撤回的内容读回来，模型仍然"记得"—— 那是假撤回。
func (s *Server) truncateConversationTranscript(convID int64, dropTurns int) error {
	if s.m == nil || strings.TrimSpace(s.m.dir) == "" {
		return nil
	}
	key := "conv-" + strconv.FormatInt(convID, 10)
	n, err := dropLastTurns(filepath.Join(s.m.dir, "transcripts", key+".jsonl"), dropTurns)
	if err != nil {
		return err
	}
	if n > 0 {
		log.Printf("[conv %d] transcript %s 已回退，删掉 %d 行", convID, key, n)
	}
	return nil
}

// truncateTaskTranscript 撤掉任务主会话 transcript 的最后轮次。
func (s *Server) truncateTaskTranscript(expID int64, dropTurns int) error {
	if s.m == nil || strings.TrimSpace(s.m.dir) == "" {
		return nil
	}
	key := "exp" + strconv.FormatInt(expID, 10) + "-main"
	n, err := dropLastTurns(filepath.Join(s.m.dir, "transcripts", key+".jsonl"), dropTurns)
	if err != nil {
		return err
	}
	if n > 0 {
		log.Printf("[exp %d] transcript %s 已回退，删掉 %d 行", expID, key, n)
	}
	return nil
}
