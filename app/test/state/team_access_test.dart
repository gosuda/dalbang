// The role table of the Teams section of docs/api.md, typed here cell by
// cell from the document, against what the client offers each role.
import 'package:dalbang/api/api.dart';
import 'package:dalbang/state/team_access.dart';
import 'package:flutter_test/flutter_test.dart';

const owner = TeamRole.owner;
const manager = TeamRole.manager;
const member = TeamRole.member;

/// PUT /v1/teams/{id}/policy: owner yes, manager and member forbidden.
const policyColumn = {owner: true, manager: false, member: false};

/// POST /v1/invites with team_role: an owner any, a manager only member
/// ("may set no role but member"), a member forbidden.
const inviteColumn = {
  owner: {manager, member},
  manager: {member},
  member: <TeamRole>{},
};

/// PUT /v1/teams/{id}/members/{account_id}: the roles an actor may move a
/// member of each role to, a change of role only. Owner: any. Manager:
/// members only, to member, which is no change. Member: forbidden.
const roleTable = {
  (owner, owner): {manager, member},
  (owner, manager): {owner, member},
  (owner, member): {owner, manager},
  (manager, owner): <TeamRole>{},
  (manager, manager): <TeamRole>{},
  (manager, member): <TeamRole>{},
  (member, owner): <TeamRole>{},
  (member, manager): <TeamRole>{},
  (member, member): <TeamRole>{},
};

/// DELETE /v1/teams/{id}/members/{account_id}, by actor, target and
/// whether the target is the actor: owner yes; manager members only, and
/// itself; member itself.
const removeTable = {
  (owner, owner, false): true,
  (owner, manager, false): true,
  (owner, member, false): true,
  (owner, owner, true): true,
  (manager, owner, false): false,
  (manager, manager, false): false,
  (manager, member, false): true,
  (manager, manager, true): true,
  (member, owner, false): false,
  (member, manager, false): false,
  (member, member, false): false,
  (member, member, true): true,
};

void main() {
  test('only an owner sets the policy', () {
    for (final role in TeamRole.values) {
      expect(maySetPolicy(role), policyColumn[role], reason: role.name);
    }
  });

  test('each role invites with the team roles it may give', () {
    for (final role in TeamRole.values) {
      expect(
        invitableRoles(role).toSet(),
        inviteColumn[role],
        reason: role.name,
      );
    }
  });

  test('each role moves each other role only where the table allows', () {
    for (final actor in TeamRole.values) {
      for (final from in TeamRole.values) {
        expect(
          assignableRoles(actor, from).toSet(),
          roleTable[(actor, from)],
          reason: '${actor.name} moving a ${from.name}',
        );
      }
    }
  });

  test('each role removes only where the table allows, and leaves', () {
    for (final MapEntry(key: (actor, target, self), value: allowed)
        in removeTable.entries) {
      expect(
        mayRemove(actor, target, self: self),
        allowed,
        reason: '${actor.name} removing a ${target.name}, self: $self',
      );
    }
  });
}
