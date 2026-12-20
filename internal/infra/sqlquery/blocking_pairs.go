// SPDX-License-Identifier: Apache-2.0
package sqlquery

// BlockingPairsSQL is the query of ListBlockingPairs. Its arguments are the
// adapter and type of blocked_by links, those of blocks links, and the
// instance. UNION drops the second direction of a link stored both ways.
const BlockingPairsSQL = `SELECT w.id, w.title, w.current_step_id, b.id, b.title, b.current_step_id, b.instance_id
	FROM (
		SELECT work_item_id AS blocked_id, external_id AS blocker_id FROM external_links WHERE adapter = ? AND service_type = ?
		UNION
		SELECT external_id, work_item_id FROM external_links WHERE adapter = ? AND service_type = ?
	) l
	JOIN work_items w ON w.id = l.blocked_id
	JOIN work_items b ON b.id = l.blocker_id
	WHERE w.instance_id = ? AND w.id <> b.id
	ORDER BY w.created_at, w.id, b.created_at, b.id`
