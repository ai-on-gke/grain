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

// GitHub's runner runs JavaScript actions (actions/checkout,
// actions/upload-artifact, ...) in a `container:` job with a node of its
// own that it mounts into the container, so an image with no node --
// debian:bookworm-slim -- runs them anyway. act runs them with the first
// `node` on the image's PATH, and with none there every one of them
// fails with exit 127.
//
// grain's guest builds act with a patch for this
// (Granulefile.act-container-node.patch): --container-node names a
// node, inside the job container, that act runs JavaScript actions with
// when the image has none of its own. A node the image ships is still
// the one used, so a job whose image has node behaves as it did. Only the
// actions are given it: the image's PATH is left alone, so what a `run:`
// step calls node is still the image's, as on GitHub.
//
// The node travels the way the package cache's CA does (container_ca.go):
// the guest copies its own into act's tool cache volume, which act mounts
// into every job container, and act is pointed at the copy. The guest's
// node is a glibc build, so it serves glibc images; on a musl image such
// as alpine it cannot start, which fails the action just as the missing
// node did before.

// ContainerNodePath is where, inside a job container, the guest's node
// is found: a directory of act's tool cache no setup-* action installs a
// tool under.
const ContainerNodePath = toolCachePath + "/.grain-node/bin/node"

// containerNodeFlag is the act flag the patch adds.
const containerNodeFlag = "--container-node"

// containerNodeScript is the part of the act script that hands a
// container job's JavaScript actions the guest's node. It does nothing
// where the guest has no node, or where its act is one without the
// patch (`grit act` on a laptop, an older guest image): act is then run
// exactly as it was.
//
// The copy is made only when the volume's differs from the guest's, so
// the ~100 MB binary is written once per guest rather than once per job.
// Like the CA's copy it is made as root, since the volume's files belong
// to root wherever docker keeps them.
func containerNodeScript() string {
	return "case \"$(act --help 2>&1)\" in *" + containerNodeFlag + "*) grain_act_node=1 ;; *) grain_act_node= ;; esac\n" +
		"if [ -n \"$grain_act_node\" ] && grain_node=$(command -v node) && grain_node=$(readlink -f \"$grain_node\"); then\n" +
		"  grain_sudo=\n" +
		"  if [ \"$(id -u)\" != 0 ]; then grain_sudo='sudo -n'; fi\n" +
		"  docker volume create " + toolCacheVolume + " >/dev/null\n" +
		"  grain_toolcache=$(docker volume inspect --format '{{.Mountpoint}}' " + toolCacheVolume + ")\n" +
		"  grain_node_copy=\"$grain_toolcache/" + ContainerNodePath[len(toolCachePath)+1:] + "\"\n" +
		"  if ! $grain_sudo cmp -s \"$grain_node\" \"$grain_node_copy\"; then\n" +
		"    $grain_sudo install -D -m 0755 \"$grain_node\" \"$grain_node_copy\"\n" +
		"  fi\n" +
		"  set -- \"$@\" " + containerNodeFlag + " " + shellWord(ContainerNodePath) + "\n" +
		"fi\n"
}
