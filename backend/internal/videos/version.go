package videos

// CurrentVersionJoin uses the first version until a version is explicitly activated.
const CurrentVersionJoin = `video_versions AS vv ON vv.video_id = v.id
	AND (vv.id = v.active_version_id OR (v.active_version_id IS NULL AND vv.revision = 1))`
