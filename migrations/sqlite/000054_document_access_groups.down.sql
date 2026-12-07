DROP TABLE kb_document_grants;
DROP TABLE kb_document_policies;
DROP TABLE kb_document_group_members;
DROP TABLE kb_document_groups;
-- Keep the partial membership index. Restoring the old index would fail for users who have rejoined.
