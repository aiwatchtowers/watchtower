package db

// WatchmanGoalOwnCTE is goal ?1's target and its descendants, except the
// subtree of a descendant with a goal of its own: the set a goal answers for.
// A caller appends its SELECT and binds the goal's target id as ?1.
const WatchmanGoalOwnCTE = watchmanGoalOwnCTE
