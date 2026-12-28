// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"fmt"
	"maps"
	"net/url"
	"strings"
)

// envRuntime tells Adjutant's unified image, which holds both runners, which one
// to start. Images with a single runner ignore it.
const envRuntime = "ADJUTANT_RUNTIME"

// runtimeEnv returns a copy of env that names runtime (one of the runtime
// constants), unless env already chooses one.
func runtimeEnv(env map[string]string, runtime string) map[string]string {
	out := map[string]string{envRuntime: "adjutant-" + runtime}
	maps.Copy(out, env)
	return out
}

// workerEnv adds to a spec's environment which runtime to start, where the
// worker's keys are, as paths only, and how Sharkfin's and Git's own tools use
// them. Whatever the spec already sets wins. There is one key per minter, so the variables match the
// files that mintKeys delivers.
func (d *Driver) workerEnv(spec map[string]string, runtime string) map[string]string {
	env := map[string]string{}
	for _, m := range d.cfg.Minters {
		env[strings.ToUpper(m.Service())+"_TOKEN_FILE"] = keyPath(m.Service())
		if _, ownGitConfig := spec["GIT_CONFIG_COUNT"]; m.Service() == "combine" && !ownGitConfig {
			maps.Copy(env, gitCredentialEnv(spec["COMBINE_URL"], keyPath(m.Service())))
		}
	}
	if u := spec["SHARKFIN_URL"]; u != "" {
		env["SHARKFIN_DAEMON"] = u // the Sharkfin CLI's name for it
	}
	maps.Copy(env, spec)
	return runtimeEnv(env, runtime)
}

// gitCredentialEnv makes git sign in at combineURL, and nowhere else, with the
// key in keyFile, which is read whenever git asks. Combine takes an API key as
// the password of any user.
func gitCredentialEnv(combineURL, keyFile string) map[string]string {
	u, err := url.Parse(combineURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	setting := "credential." + u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/") + ".helper"
	return map[string]string{
		"GIT_CONFIG_COUNT": "2",
		// An empty helper drops those configured in the image, which could
		// otherwise answer first or store the key elsewhere.
		"GIT_CONFIG_KEY_0":   setting,
		"GIT_CONFIG_VALUE_0": "",
		"GIT_CONFIG_KEY_1":   setting,
		"GIT_CONFIG_VALUE_1": fmt.Sprintf(`!f() { test "$1" = get && key=$(cat %s) && printf 'username=worker\npassword=%%s\n' "$key"; }; f`, keyFile),
	}
}
