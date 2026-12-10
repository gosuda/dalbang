// What a team role may do, as the route table of the Teams section of
// docs/api.md says. The screens offer only what this allows; the server
// decides, and a refusal it still answers is shown and the team read again.
library;

import '../api/api.dart';

/// Whether a member may change the team's name and policy.
bool maySetPolicy(TeamRole role) => role == TeamRole.owner;

/// Whether a member may read the team's audit log: owners and managers.
bool mayReadAudit(TeamRole role) => role != TeamRole.member;

/// The team roles actor may give in an invite into its team: an owner
/// either, a manager only member, a member none.
List<TeamRole> invitableRoles(TeamRole actor) => switch (actor) {
  TeamRole.owner => const [TeamRole.manager, TeamRole.member],
  TeamRole.manager => const [TeamRole.member],
  TeamRole.member => const [],
};

/// The roles actor may move a member from role from to: an owner any, a
/// manager only a member to member, a member none. A move to the role the
/// member has already is no change, so it is never offered.
List<TeamRole> assignableRoles(TeamRole actor, TeamRole from) => [
  for (final to in TeamRole.values)
    if (to != from &&
        switch (actor) {
          TeamRole.owner => true,
          TeamRole.manager => from == TeamRole.member && to == TeamRole.member,
          TeamRole.member => false,
        })
      to,
];

/// Whether actor may remove a member whose role is target; self is the
/// actor itself, which every role may remove: that is leaving.
bool mayRemove(TeamRole actor, TeamRole target, {required bool self}) =>
    self ||
    switch (actor) {
      TeamRole.owner => true,
      TeamRole.manager => target == TeamRole.member,
      TeamRole.member => false,
    };
