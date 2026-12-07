// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package actions

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The node flag comes before exec, and only for a job that asks for it.
func TestActScriptForContainerPassesTheNodeFlagOnlyWhenAsked(t *testing.T) {
	without := ActScriptForContainer(".github/workflows/ci.yml", "test", "push", "", nil, false)
	if strings.Contains(without, containerNodeFlag) {
		t.Errorf("a job not asking for node was given one:\n%s", without)
	}
	with := ActScriptForContainer(".github/workflows/ci.yml", "test", "push", "", nil, true)
	flag := strings.Index(with, containerNodeFlag+" '"+ContainerNodePath+"'")
	if flag < 0 || flag > strings.Index(with, "exec \"$@\"") {
		t.Errorf("node flag missing or after exec:\n%s", with)
	}
}

// The script run for real, against a stand-in act, docker and node: with
// an act that has the flag, the guest's node lands in act's tool cache
// volume (once) and act is pointed at it; with an act that lacks it, or
// a guest with no node, act runs as it always did.
func TestActScriptForContainerCopiesTheGuestsNode(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	for _, tc := range []struct {
		name          string
		patchedAct    bool
		guestHasNode  bool
		wantNodeGiven bool
	}{
		{"patched act", true, true, true},
		{"upstream act", false, true, false},
		{"no node on the guest", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			volume := filepath.Join(root, "volume")
			bin := filepath.Join(root, "bin")
			args := filepath.Join(root, "act-args")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			help := "      --container-options string\n"
			if tc.patchedAct {
				help += "      --container-node string\n"
			}
			stubs := map[string]string{
				"act":    "#!/bin/sh\nif [ \"$1\" = --help ]; then printf '%s' '" + help + "'; exit 0; fi\nprintf '%s\\n' \"$@\" > " + args + "\n",
				"docker": "#!/bin/sh\nif [ \"$2\" = inspect ]; then echo " + volume + "; fi\n",
				"id":     "#!/bin/sh\necho 0\n",
			}
			if tc.guestHasNode {
				stubs["node"] = "#!/bin/sh\necho guest node\n"
			}
			for name, body := range stubs {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// The guest's PATH, with any node the test machine has left
			// off it, so "no node on the guest" means none.
			path := bin + ":/usr/bin:/bin"
			script := ActScriptForContainer(".github/workflows/ci.yml", "test", "push", "", nil, true)
			copied := filepath.Join(volume, ".grain-node", "bin", "node")
			for run := 0; run < 2; run++ {
				cmd := exec.Command("bash", "-c", script)
				cmd.Env = append(os.Environ(), "PATH="+path)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("script failed: %v\n%s\n%s", err, out, script)
				}
				got, err := os.ReadFile(args)
				if err != nil {
					t.Fatal(err)
				}
				given := strings.Contains(string(got), containerNodeFlag+"\n"+ContainerNodePath+"\n")
				if given != tc.wantNodeGiven {
					t.Fatalf("run %d: node given = %v, want %v:\n%s", run, given, tc.wantNodeGiven, got)
				}
				info, statErr := os.Stat(copied)
				if !tc.wantNodeGiven {
					if statErr == nil {
						t.Errorf("node was copied into the volume anyway")
					}
					return
				}
				if statErr != nil || info.Mode().Perm() != 0o755 {
					t.Fatalf("run %d: copied node = %v, %v", run, info, statErr)
				}
				if b, _ := os.ReadFile(copied); string(b) != stubs["node"] {
					t.Errorf("run %d: copied node = %q", run, b)
				}
				if run == 0 {
					// A second job on the same guest finds the copy in
					// place and leaves it alone.
					if err := os.Chmod(copied, 0o755|os.ModeSticky); err != nil {
						t.Fatal(err)
					}
				} else if info.Mode()&os.ModeSticky == 0 {
					t.Errorf("the second run copied node again")
				}
			}
		})
	}
}
