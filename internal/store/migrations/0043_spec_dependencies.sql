-- Specs of other modules or work items that a spec builds on, as the spec
-- writer named them: it isn't coded on its own until they are merged.
CREATE TABLE spec_dependencies (
    spec_id    INTEGER NOT NULL REFERENCES specs(id) ON DELETE CASCADE,
    depends_on INTEGER NOT NULL REFERENCES specs(id) ON DELETE CASCADE,
    PRIMARY KEY (spec_id, depends_on),
    CHECK (spec_id != depends_on)
);
CREATE INDEX spec_dependencies_on ON spec_dependencies(depends_on);
