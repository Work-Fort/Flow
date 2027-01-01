// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// messageReactions is what the fake keeps for /api/v1/messages/{id}/reactions.
type messageReactions struct {
	// groups are the reactions by message ID, in the order they first came.
	groups map[int64][]*reactionGroup
	// custom are the custom emojis' names by ID.
	custom map[string]string
	// hidden are the channels that a user may not read: {user, channel}.
	hidden map[[2]string]bool
	// callers are the users of all calls, in order.
	callers []string
	// loseReplies is how many changes are made but answered with 503.
	loseReplies int
}

type reactionGroup struct {
	emoji, customID string
	users           []string
}

// AddCustomEmoji puts a custom emoji in the catalog.
func (s *FakeSharkfin) AddCustomEmoji(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.messageReactions.custom == nil {
		s.messageReactions.custom = map[string]string{}
	}
	s.messageReactions.custom[id] = name
}

// HideChannel decides whether channel is hidden from user.
func (s *FakeSharkfin) HideChannel(user, channel string, hidden bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.messageReactions.hidden == nil {
		s.messageReactions.hidden = map[[2]string]bool{}
	}
	s.messageReactions.hidden[[2]string{user, channel}] = hidden
}

// LoseReactionReplies makes the next n changes of reactions happen, but answers
// them with 503.
func (s *FakeSharkfin) LoseReactionReplies(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messageReactions.loseReplies = n
}

// ReactionCallers returns who read or changed the reactions of messages, in
// order. Whoever has no user's token is "service".
func (s *FakeSharkfin) ReactionCallers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messageReactions.callers)
}

// tokenUser returns the username in a JWT, unverified, or "service" for any other
// token and "" without one.
func tokenUser(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "service"
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Username string `json:"preferred_username"`
	}
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.Username == "" {
		return "service"
	}
	return claims.Username
}

// serveMessageReactions adds the reaction routes by message ID. Like Sharkfin,
// they answer 401 without a sign-in, 403 when the caller may not read the channel
// and 404 for unknown messages and custom emojis.
func (s *FakeSharkfin) serveMessageReactions(mux *http.ServeMux) {
	handle := func(w http.ResponseWriter, r *http.Request) {
		user := tokenUser(r)
		s.mu.Lock()
		defer s.mu.Unlock()
		m := &s.messageReactions
		m.callers = append(m.callers, user)
		if user == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		i := slices.IndexFunc(s.messages, func(msg SharkfinMessage) bool { return msg.ID == id })
		if i < 0 {
			http.Error(w, "message not found", http.StatusNotFound)
			return
		}
		channel := s.messages[i].Channel
		if m.hidden[[2]string{user, channel}] {
			http.Error(w, "forbidden by policy", http.StatusForbidden)
			return
		}
		answer := map[string]any{"message_id": strconv.FormatInt(id, 10), "channel": channel}
		if r.Method != http.MethodGet {
			emoji, customID := r.PathValue("emoji"), r.PathValue("custom_emoji_id")
			if customID != "" {
				name, ok := m.custom[customID]
				if !ok {
					http.Error(w, "custom emoji not found", http.StatusNotFound)
					return
				}
				emoji = ":" + name + ":"
			}
			add := r.Method == http.MethodPut
			answer["emoji"], answer["added"] = emoji, add
			answer["changed"] = m.change(id, emoji, customID, user, add)
			if m.loseReplies > 0 {
				m.loseReplies--
				http.Error(w, "reply lost", http.StatusServiceUnavailable)
				return
			}
		}
		groups := []map[string]any{}
		for _, g := range m.groups[id] {
			group := map[string]any{"emoji": g.emoji, "count": len(g.users), "users": g.users}
			if g.customID != "" {
				group["custom_emoji_id"] = g.customID
				group["custom_emoji"] = map[string]any{"id": g.customID, "kind": "CUSTOM_MEDIA_KIND_EMOJI", "name": strings.Trim(g.emoji, ":")}
			}
			groups = append(groups, group)
		}
		answer["reactions"] = groups
		writeJSON(w, http.StatusOK, answer)
	}
	const path = " /api/v1/messages/{id}/reactions"
	mux.HandleFunc("GET"+path, handle)
	for _, method := range []string{"PUT", "DELETE"} {
		mux.HandleFunc(method+path+"/{emoji}", handle)
		mux.HandleFunc(method+path+"/custom/{custom_emoji_id}", handle)
	}
}

// change adds or removes user's reaction and returns whether that changed anything.
func (m *messageReactions) change(id int64, emoji, customID, user string, add bool) bool {
	if m.groups == nil {
		m.groups = map[int64][]*reactionGroup{}
	}
	i := slices.IndexFunc(m.groups[id], func(g *reactionGroup) bool { return g.emoji == emoji && g.customID == customID })
	if add {
		if i < 0 {
			m.groups[id] = append(m.groups[id], &reactionGroup{emoji: emoji, customID: customID, users: []string{user}})
			return true
		}
		if g := m.groups[id][i]; !slices.Contains(g.users, user) {
			g.users = append(g.users, user)
			return true
		}
		return false
	}
	if i < 0 || !slices.Contains(m.groups[id][i].users, user) {
		return false
	}
	g := m.groups[id][i]
	g.users = slices.DeleteFunc(g.users, func(u string) bool { return u == user })
	if len(g.users) == 0 {
		m.groups[id] = slices.Delete(m.groups[id], i, i+1)
	}
	return true
}
