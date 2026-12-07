CREATE TABLE kb_document_grants_old (
    knowledge_base_id VARCHAR(36) NOT NULL REFERENCES knowledge_bases(id) ON DELETE CASCADE,
    group_id VARCHAR(36) NOT NULL REFERENCES kb_document_groups(id) ON DELETE CASCADE,
    role VARCHAR(8) NOT NULL CHECK (role IN ('viewer', 'editor')),
    PRIMARY KEY (knowledge_base_id, group_id)
);
-- Copy before dropping anything. A new grant makes the downgrade fail.
INSERT INTO kb_document_grants_old (knowledge_base_id, group_id, role)
    SELECT knowledge_base_id, group_id, role FROM kb_document_grants;
DROP TABLE kb_document_grants;
ALTER TABLE kb_document_grants_old RENAME TO kb_document_grants;
CREATE INDEX idx_kb_document_grants_group ON kb_document_grants(group_id);
