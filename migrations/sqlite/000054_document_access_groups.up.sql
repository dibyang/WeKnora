-- Match the PostgreSQL constraint: a soft-deleted membership must not block a new membership.
DROP INDEX IF EXISTS idx_tenant_members_user_tenant_unique;
CREATE UNIQUE INDEX idx_tenant_members_user_tenant_unique
    ON tenant_members(user_id, tenant_id) WHERE deleted_at IS NULL;

CREATE TABLE kb_document_groups (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    name VARCHAR(120) NOT NULL,
    created_by VARCHAR(36) NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (tenant_id, name)
);

CREATE TABLE kb_document_group_members (
    group_id VARCHAR(36) NOT NULL REFERENCES kb_document_groups(id) ON DELETE CASCADE,
    membership_id BIGINT NOT NULL REFERENCES tenant_members(id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, membership_id)
);

CREATE TABLE kb_document_policies (
    knowledge_base_id VARCHAR(36) PRIMARY KEY REFERENCES knowledge_bases(id) ON DELETE CASCADE,
    state VARCHAR(16) NOT NULL CHECK (state IN ('preparing', 'restricted')),
    changed_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE kb_document_grants (
    knowledge_base_id VARCHAR(36) NOT NULL REFERENCES knowledge_bases(id) ON DELETE CASCADE,
    group_id VARCHAR(36) NOT NULL REFERENCES kb_document_groups(id) ON DELETE CASCADE,
    role VARCHAR(8) NOT NULL CHECK (role IN ('viewer', 'editor')),
    PRIMARY KEY (knowledge_base_id, group_id)
);

CREATE INDEX idx_kb_document_grants_group ON kb_document_grants(group_id);
