package http

import "fmt"

// audience is who may call a route, as docs/api.md says of it.
type audience int

const (
	// anyone: no session, such as the probes, sign-in, setup, accepting an
	// invite, sign-in returns and published pages.
	anyone audience = iota
	// keyHolder: whoever holds the route's own key, as a webhook's, or the
	// token Bot Framework signs for a Teams channel's app.
	keyHolder
	// socketSession: a session the WebSocket's first message presents.
	socketSession
	// ownAccount: a session, on its own account's data; another account's
	// IDs answer not_found.
	ownAccount
	// instanceAdmin: a session of the instance admin, and for an invite
	// into a team, of that team's owner or manager.
	instanceAdmin
	// teamRole: a session whose role in the team the route names, or its
	// own, allows the route's action; another team's data answers
	// not_found.
	teamRole
)

// access is who may call a route. The use case behind it decides each
// call, team roles included, by port.TeamRole.Allows; the tests read
// this table to call every route as each kind of caller.
type access struct {
	who audience
}

// routeAccess bounds every route by method and path. New refuses a route
// without a row, so no route ships whose callers nobody decided.
var routeAccess = map[string]access{
	"GET /healthz":                               {who: anyone},
	"GET /readyz":                                {who: anyone},
	"GET /v1/version":                            {who: anyone},
	"POST /v1/setup":                             {who: anyone},
	"POST /v1/sessions":                          {who: anyone},
	"POST /v1/sessions/refresh":                  {who: anyone},
	"DELETE /v1/sessions/current":                {who: ownAccount},
	"GET /v1/me":                                 {who: ownAccount},
	"POST /v1/invites":                           {who: instanceAdmin},
	"POST /v1/invites/accept":                    {who: anyone},
	"GET /v1/computer":                           {who: ownAccount},
	"POST /v1/computer/wake":                     {who: ownAccount},
	"POST /v1/computer/hibernate":                {who: ownAccount},
	"POST /v1/computer/reset":                    {who: ownAccount},
	"POST /v1/computer/recover":                  {who: ownAccount},
	"GET /v1/computer/screen":                    {who: socketSession},
	"GET /v1/usage":                              {who: ownAccount},
	"GET /v1/server":                             {who: anyone},
	"GET /v1/server/status":                      {who: ownAccount},
	"GET /v1/models":                             {who: ownAccount},
	"GET /v1/bots":                               {who: ownAccount},
	"POST /v1/bots":                              {who: ownAccount},
	"PUT /v1/bots/{id}":                          {who: ownAccount},
	"POST /v1/bots/{id}/archive":                 {who: ownAccount},
	"POST /v1/bots/{id}/messages":                {who: ownAccount},
	"GET /v1/bots/{id}/events":                   {who: socketSession},
	"POST /v1/tasks/{id}/stop":                   {who: ownAccount},
	"POST /v1/approvals/{id}/decision":           {who: ownAccount},
	"GET /v1/rules":                              {who: ownAccount},
	"POST /v1/rules":                             {who: ownAccount},
	"PUT /v1/rules/{id}":                         {who: ownAccount},
	"DELETE /v1/rules/{id}":                      {who: ownAccount},
	"GET /v1/images/{ref}":                       {who: ownAccount},
	"GET /v1/vault/items":                        {who: ownAccount},
	"POST /v1/vault/items":                       {who: ownAccount},
	"PUT /v1/vault/items/{id}":                   {who: ownAccount},
	"DELETE /v1/vault/items/{id}":                {who: ownAccount},
	"POST /v1/secure-forms/{id}/answer":          {who: ownAccount},
	"POST /v1/secure-forms/{id}/decline":         {who: ownAccount},
	"GET /v1/computer/files":                     {who: ownAccount},
	"GET /v1/computer/files/content":             {who: ownAccount},
	"PUT /v1/computer/files/content":             {who: ownAccount},
	"GET /v1/bots/{id}/memory":                   {who: ownAccount},
	"PUT /v1/memory/{id}":                        {who: ownAccount},
	"POST /v1/memory/{id}/decision":              {who: ownAccount},
	"DELETE /v1/memory/{id}":                     {who: ownAccount},
	"GET /v1/bots/{id}/routines":                 {who: ownAccount},
	"POST /v1/bots/{id}/routines":                {who: ownAccount},
	"PUT /v1/routines/{id}":                      {who: ownAccount},
	"DELETE /v1/routines/{id}":                   {who: ownAccount},
	"POST /v1/routines/{id}/test":                {who: ownAccount},
	"GET /v1/routines/{id}/runs":                 {who: ownAccount},
	"POST /v1/hooks/{trigger_id}":                {who: keyHolder},
	"GET /v1/skills":                             {who: ownAccount},
	"POST /v1/skills":                            {who: ownAccount},
	"GET /v1/skills/{id}":                        {who: ownAccount},
	"PUT /v1/skills/{id}":                        {who: ownAccount},
	"DELETE /v1/skills/{id}":                     {who: ownAccount},
	"POST /v1/skills/{id}/publish":               {who: teamRole},
	"GET /v1/pages":                              {who: ownAccount},
	"DELETE /v1/pages/{id}":                      {who: ownAccount},
	"GET /p/{id}":                                {who: anyone},
	"GET /v1/mcp-servers":                        {who: ownAccount},
	"POST /v1/mcp-servers":                       {who: ownAccount},
	"PUT /v1/mcp-servers/{id}":                   {who: ownAccount},
	"DELETE /v1/mcp-servers/{id}":                {who: ownAccount},
	"POST /v1/mcp-servers/{id}/connect":          {who: ownAccount},
	"GET /v1/mcp/oauth/callback":                 {who: anyone},
	"POST /v1/mcp/oauth/finish":                  {who: ownAccount},
	"POST /v1/mcp-elicitations/{id}/answer":      {who: ownAccount},
	"GET /v1/channels":                           {who: ownAccount},
	"POST /v1/bots/{id}/channels":                {who: ownAccount},
	"POST /v1/speech/transcriptions":             {who: ownAccount},
	"POST /v1/bots/{id}/voice-memos":             {who: ownAccount},
	"GET /v1/bots/{id}/voice":                    {who: socketSession},
	"PUT /v1/channels/{id}":                      {who: ownAccount},
	"DELETE /v1/channels/{id}":                   {who: ownAccount},
	"POST /v1/channels/{id}/test":                {who: ownAccount},
	"POST /v1/channels/{id}/teams/activities":    {who: keyHolder},
	"POST /v1/bots/{id}/x-link":                  {who: ownAccount},
	"GET /v1/x/oauth/callback":                   {who: anyone},
	"POST /v1/x/oauth/finish":                    {who: ownAccount},
	"POST /v1/teams":                             {who: instanceAdmin},
	"GET /v1/teams":                              {who: instanceAdmin},
	"GET /v1/team":                               {who: teamRole},
	"PUT /v1/teams/{id}/policy":                  {who: teamRole},
	"GET /v1/teams/{id}/members":                 {who: teamRole},
	"PUT /v1/teams/{id}/members/{account_id}":    {who: teamRole},
	"DELETE /v1/teams/{id}/members/{account_id}": {who: teamRole},
	"POST /v1/teams/join":                        {who: ownAccount},
	"GET /v1/teams/{id}/audit":                   {who: teamRole},
	"POST /v1/bots/{id}/share":                   {who: teamRole},
	"GET /v1/team/bots":                          {who: teamRole},
	"POST /v1/team/bots/{id}/chat":               {who: teamRole},
	"GET /v1/team/skills":                        {who: teamRole},
	"PUT /v1/teams/{id}/sso":                     {who: instanceAdmin},
	"DELETE /v1/teams/{id}/sso":                  {who: instanceAdmin},
	"POST /v1/sso/start":                         {who: anyone},
	"POST /v1/sso/link":                          {who: ownAccount},
	"GET /v1/sso/callback":                       {who: anyone},
	"POST /v1/sso/exchange":                      {who: anyone},
	"POST /v1/app-sign-in/codes":                 {who: ownAccount},
	"POST /v1/app-sign-in/token":                 {who: anyone},
	"PUT /v1/me/email":                           {who: ownAccount},
	"POST /v1/email-confirmations":               {who: ownAccount},
	"POST /v1/email-confirmations/confirm":       {who: anyone},
	"POST /v1/push-subscriptions":                {who: ownAccount},
	"DELETE /v1/push-subscriptions/{id}":         {who: ownAccount},
	"POST /v1/attentions/{id}/acknowledge":       {who: ownAccount},
}

// checkAccess fails unless routeAccess has a row for each route and a route
// for each row, so the table is exactly the API.
func checkAccess(routes []route) error {
	served := map[string]bool{}

	for _, r := range routes {
		key := r.method + " " + r.path
		if _, ok := routeAccess[key]; !ok {
			return fmt.Errorf("route %s has no row in routeAccess: name who may call it", key)
		}

		served[key] = true
	}

	for key := range routeAccess {
		if !served[key] {
			return fmt.Errorf("routeAccess has a row for %s, which no route serves", key)
		}
	}

	return nil
}
