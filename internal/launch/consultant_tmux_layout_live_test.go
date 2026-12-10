package launch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

type tmuxLayoutBox struct {
	width, height, left, top int
}

type tmuxLayoutNode struct {
	box      tmuxLayoutBox
	pane     int
	children []tmuxLayoutNode
}

type tmuxLayoutParser struct {
	text string
	pos  int
}

func (p *tmuxLayoutParser) field(delimiters string) (int, byte, error) {
	start := p.pos
	for p.pos < len(p.text) && !strings.ContainsRune(delimiters, rune(p.text[p.pos])) {
		p.pos++
	}
	if start == p.pos {
		return 0, 0, fmt.Errorf("missing number at byte %d", start)
	}
	value, err := strconv.Atoi(p.text[start:p.pos])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid layout number at byte %d: %w", start, err)
	}
	if p.pos == len(p.text) {
		return value, 0, nil
	}
	return value, p.text[p.pos], nil
}

func (p *tmuxLayoutParser) take(want byte) error {
	if p.pos >= len(p.text) || p.text[p.pos] != want {
		return fmt.Errorf("layout delimiter at byte %d is not %q", p.pos, want)
	}
	p.pos++
	return nil
}

func (p *tmuxLayoutParser) node() (tmuxLayoutNode, error) {
	var node tmuxLayoutNode
	width, _, err := p.field("x")
	if err != nil {
		return node, err
	}
	if err := p.take('x'); err != nil {
		return node, err
	}
	height, _, err := p.field(",")
	if err != nil {
		return node, err
	}
	if err := p.take(','); err != nil {
		return node, err
	}
	left, _, err := p.field(",")
	if err != nil {
		return node, err
	}
	if err := p.take(','); err != nil {
		return node, err
	}
	top, delimiter, err := p.field(",{[")
	if err != nil {
		return node, err
	}
	node.box = tmuxLayoutBox{width: width, height: height, left: left, top: top}
	switch delimiter {
	case ',':
		if err := p.take(','); err != nil {
			return node, err
		}
		pane, _, err := p.field(",}]")
		if err != nil {
			return node, err
		}
		node.pane = pane + 1
		return node, nil
	case '{', '[':
		if err := p.take(delimiter); err != nil {
			return node, err
		}
		closing := byte('}')
		if delimiter == '[' {
			closing = ']'
		}
		for {
			child, err := p.node()
			if err != nil {
				return node, err
			}
			node.children = append(node.children, child)
			if p.pos >= len(p.text) {
				return node, fmt.Errorf("unclosed layout group")
			}
			if p.text[p.pos] == closing {
				p.pos++
				return node, nil
			}
			if err := p.take(','); err != nil {
				return node, err
			}
		}
	default:
		return node, fmt.Errorf("layout node has no pane or group at byte %d", p.pos)
	}
}

func parseTmuxLayoutPanes(value string) (tmuxLayoutBox, map[int]tmuxLayoutBox, error) {
	checksum := strings.IndexByte(value, ',')
	if checksum < 1 {
		return tmuxLayoutBox{}, nil, fmt.Errorf("tmux layout has no checksum separator")
	}
	parser := tmuxLayoutParser{text: value[checksum+1:]}
	root, err := parser.node()
	if err != nil {
		return tmuxLayoutBox{}, nil, err
	}
	if parser.pos != len(parser.text) {
		return tmuxLayoutBox{}, nil, fmt.Errorf("trailing tmux layout at byte %d", parser.pos)
	}
	panes := make(map[int]tmuxLayoutBox)
	var collect func(tmuxLayoutNode) error
	collect = func(node tmuxLayoutNode) error {
		if node.pane > 0 {
			id := node.pane - 1
			if _, exists := panes[id]; exists {
				return fmt.Errorf("duplicate pane %d in tmux layout", id)
			}
			panes[id] = node.box
		}
		for _, child := range node.children {
			if err := collect(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := collect(root); err != nil {
		return tmuxLayoutBox{}, nil, err
	}
	return root.box, panes, nil
}

func TestParseTmuxLayoutPanes(t *testing.T) {
	root, panes, err := parseTmuxLayoutPanes("abcd,240x60,0,0{168x60,0,0,1,35x60,169,0,2,35x60,205,0[35x30,205,0,3,35x29,205,31,4]}")
	if err != nil {
		t.Fatal(err)
	}
	if root.width != 240 || len(panes) != 4 || panes[4] != (tmuxLayoutBox{width: 35, height: 29, left: 205, top: 31}) {
		t.Fatalf("parsed root=%#v panes=%#v", root, panes)
	}
}

func TestTmuxConsultantLayoutStringWidths(t *testing.T) {
	if ci := os.Getenv("CI"); ci != "1" && ci != "true" {
		t.Skip("CI-only real tmux layout proof")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	for _, consultantCount := range []int{0, 1, 2, 3} {
		t.Run(fmt.Sprintf("%d_consultants", consultantCount), func(t *testing.T) {
			testenv.LeaveCallerTmux(t)
			tmuxTmp, err := os.MkdirTemp("/tmp", "amqc")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(tmuxTmp) })
			t.Setenv("TMUX_TMPDIR", tmuxTmp)
			var declaration strings.Builder
			declaration.WriteString(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]},{"handle":"collab-2","command":["claude"]}],"layout":{"type":"main"},"consultants":[`)
			for i := 1; i <= consultantCount; i++ {
				if i > 1 {
					declaration.WriteByte(',')
				}
				fmt.Fprintf(&declaration, `{"n":%d,"program":"codex","model":"gpt-astra"}`, i)
			}
			declaration.WriteString(`]}`)
			cfg, err := ParseProjectConfig(".amq/launch.json", []byte(declaration.String()))
			if err != nil {
				t.Fatal(err)
			}
			handles := make([]string, len(cfg.Agents))
			for i, agent := range cfg.Agents {
				handles[i] = agent.Handle
			}
			root := tmuxTestRoot(t, handles...)
			backend := NewTmuxBackend("tmux")
			backend.terminalSize = func() (int, int, error) { return 0, 0, nil }
			backend.socketName = fmt.Sprintf("amq-consultant-layout-%d-%d-%d", consultantCount, os.Getpid(), time.Now().UnixNano())
			t.Cleanup(func() { stopTmuxTestServer(t, backend) })
			passthrough := filepath.Join(t.TempDir(), "amq")
			if err := os.WriteFile(passthrough, []byte("#!/bin/sh\nwhile [ \"$#\" -gt 1 ]; do shift; done\nexec \"$1\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
			agents := make([]AgentPlan, 0, len(cfg.Agents))
			for i, agent := range cfg.Agents {
				agents = append(agents, AgentPlan{
					Handle: agent.Handle, Argv: []string{"/bin/sleep", "60"}, Cwd: root.Base(),
					AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh,
					LaunchNonce: nonce, ConversationID: fmt.Sprintf("019c5a10-75d8-7eef-8db7-5ee77f70e7a%x", i+6),
				})
			}
			placement := Placement{Target: PlacementTargetSession, Layout: PlacementLayoutMain,
				Consultant: cfg.HasConsultants(), ConsultantLegacy: cfg.HasLegacyConsultant() && len(cfg.ConsultantNs()) > 0,
				ConsultantNs: cfg.ConsultantNs()}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := backend.run(ctx, backend.args("set-option", "-g", "default-size", "240x60")...); err != nil {
				t.Fatal(err)
			}
			created, err := backend.Create(CreateRequest{ProjectRoot: root.Base(), Session: "collab",
				Plan: Plan{Version: PlanVersion, Agents: agents}, AMQPath: passthrough, Root: root, Placement: &placement})
			if err != nil {
				t.Fatal(err)
			}
			paneIDs := map[string]string{}
			for _, resource := range created.Binding.Resources.Resources {
				if resource.Agent != "" {
					paneIDs[resource.Agent] = strings.TrimPrefix(resource.OpaqueID, "tmux:v1:pane:")
				}
			}
			layout, err := backend.run(ctx, backend.args("display-message", "-p", "-t", paneIDs["collab-lead"], "#{window_layout}")...)
			if err != nil {
				t.Fatal(err)
			}
			window, boxes, err := parseTmuxLayoutPanes(strings.TrimSpace(layout))
			if err != nil {
				t.Fatalf("parse real tmux layout %q: %v", layout, err)
			}
			geometry := func(handle string) tmuxLayoutBox {
				t.Helper()
				id, err := strconv.Atoi(strings.TrimPrefix(paneIDs[handle], "%"))
				if err != nil {
					t.Fatal(err)
				}
				box, ok := boxes[id]
				if !ok {
					t.Fatalf("pane %s (%s) is absent from real layout %q", handle, paneIDs[handle], layout)
				}
				return box
			}
			lead := geometry("collab-lead")
			coders := []tmuxLayoutBox{geometry("collab-1"), geometry("collab-2")}
			if coders[0].top <= lead.top || coders[1].top != coders[0].top {
				t.Fatalf("coder row is wrong in real layout %q: lead=%#v coders=%#v", layout, lead, coders)
			}
			if delta := coders[0].width - coders[1].width; delta < -2 || delta > 2 {
				t.Fatalf("coder widths differ in real layout %q: %#v", layout, coders)
			}
			if consultantCount == 0 {
				if lead.width != window.width {
					t.Fatalf("no-consultant lead does not span real layout %q: root=%#v lead=%#v", layout, window, lead)
				}
				return
			}
			consultants := make([]tmuxLayoutBox, 0, consultantCount)
			for i := 1; i <= consultantCount; i++ {
				box := geometry(fmt.Sprintf("collab-consultant-%d", i))
				if box.top != lead.top || box.left <= lead.left {
					t.Fatalf("consultant %d is outside the lead row in %q: lead=%#v box=%#v", i, layout, lead, box)
				}
				consultants = append(consultants, box)
			}
			consultantWidth := 0
			for _, box := range consultants {
				consultantWidth += box.width
				if delta := box.width - consultants[0].width; delta < -1 || delta > 1 {
					t.Fatalf("consultants do not share their row equally in %q: %#v", layout, consultants)
				}
			}
			if ratio := lead.width * 100 / (lead.width + consultantWidth); ratio < 67 || ratio > 73 {
				t.Fatalf("lead ratio is not 70%% in real layout %q: lead=%#v consultants=%#v ratio=%d", layout, lead, consultants, ratio)
			}
		})
	}
}
