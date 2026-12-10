package dashboard

import (
	"net/http"

	"github.com/gopaytech/pergent.sh/internal/store"
)

// msgTeamSkillWrite is the 403 of a skill write by a viewer of the team or a
// maintainer of another team.
const msgTeamSkillWrite = "only maintainers of this team change its skills"

// teamSkillRoutes adds a team's own skills to mux: session routes served by
// the skill library's handlers on the team's scope (teamLib). Members and
// admins read; the team's maintainers and admins write. A copy from the
// global library reads a global skill and writes a team one. The team
// installs and updates from git only from a repository it owns, or a public
// URL (teamMayRead).
func (d *Dashboard) teamSkillRoutes(mux *http.ServeMux) {
	route := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, d.Auth.Require(h)) }
	route("GET /api/teams/{id}/skills", d.teamLib(RoleViewer, d.skills))
	route("GET /api/teams/{id}/skills/{name}", d.teamLib(RoleViewer, d.skill))
	route("GET /api/teams/{id}/skills/{name}/versions/{v}", d.teamLib(RoleViewer, d.skillVersion))
	route("POST /api/teams/{id}/skills", d.teamLib(RoleMaintainer, d.createSkill))
	route("PUT /api/teams/{id}/skills/{name}", d.teamLib(RoleMaintainer, d.updateSkill))
	route("DELETE /api/teams/{id}/skills/{name}", d.teamLib(RoleMaintainer, d.deleteSkill))
	route("POST /api/teams/{id}/skills/{name}/copy", d.teamLib(RoleMaintainer, d.copySkill))
	route("POST /api/teams/{id}/library-skills/{name}/copy", d.teamLib(RoleMaintainer, d.copyFromLibrary))
	// Installing from git: a read is its requester's, who must maintain the
	// team, so even the GET needs a maintainer.
	route("POST /api/teams/{id}/skill-fetches", d.teamLib(RoleMaintainer, d.startSkillFetch))
	route("GET /api/teams/{id}/skill-fetches/{fid}", d.teamLib(RoleMaintainer, d.skillFetch))
	route("POST /api/teams/{id}/skill-fetches/{fid}/install", d.teamLib(RoleMaintainer, d.installSkills))
	route("POST /api/teams/{id}/skill-fetches/{fid}/update", d.teamLib(RoleMaintainer, d.updateSkills))
}

// teamLib serves h on the skills of the request's team {id}, once the
// session may do what need says there: 404 for a person not on the team,
// 403 msgTeamSkillWrite on a write for a viewer of the team or a maintainer
// of another one.
func (d *Dashboard) teamLib(need Role, h func(http.ResponseWriter, *http.Request, libScope)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t, _, ok := d.teamForMsg(w, r, need, msgTeamSkillWrite)
		if !ok {
			return
		}
		h(w, r, libScope{sc: store.TeamLibrary(t.ID), team: t})
	}
}
