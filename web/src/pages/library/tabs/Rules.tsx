import { createSignal, Show } from "solid-js";

import { api, keys, type ApiError, type Library, type Rule, type RuleAction } from "../../../api";
import { FormBar } from "../../../features/layout/Form";
import { toWrite } from "../../../features/libraries/library";
import { createDraft } from "../../../lib/draft";
import { useUnsavedChanges } from "../../../lib/guard";
import { run } from "../../../lib/mutate";
import { Banner, Button, Field, RuleList, Segmented } from "../../../ui";

interface RulesDraft {
  rules: Rule[];
  rule_fallback: RuleAction;
}

const NEW_RULE: Rule = { action: "deny", field: "path", op: "matches", value: "" };

/**
 * The Rules tab: which files a scan may queue. Rules change what anvil
 * touches, so nothing is saved until "Save rules" is pressed.
 */
export function RulesTab(props: { library: Library }) {
  const draft = createDraft<RulesDraft>(() => ({ rules: props.library.rules, rule_fallback: props.library.rule_fallback }));
  const [errors, setErrors] = createSignal<Record<number, string>>({});
  const [general, setGeneral] = createSignal<string | null>(null);
  const [saving, setSaving] = createSignal(false);
  useUnsavedChanges(draft.dirty, { title: "Discard unsaved rule changes?" });

  const clearErrors = () => {
    setErrors({});
    setGeneral(null);
  };
  const change = (patch: Partial<RulesDraft>) => {
    // A reported problem belongs to the rules as they were sent; an edit may have moved or fixed it.
    clearErrors();
    draft.patch(patch);
  };

  const save = async () => {
    setSaving(true);
    clearErrors();
    const saved = await run(() => api.libraries.update(props.library.id, { ...toWrite(props.library), ...draft.value() }), {
      invalidate: [keys.libraries],
      success: props.library.disabled ? `Saved the rules of ${props.library.name}.` : `Saved the rules of ${props.library.name}. A scan starts now.`,
      failure: "The rules could not be saved.",
      onError: (error: ApiError) => {
        // The daemon names the rule at fault as "rules.<index>.<field>".
        const index = /^rules\.(\d+)(\.|$)/.exec(error.field ?? "")?.[1];
        if (index !== undefined) setErrors({ [Number(index)]: error.message });
        else if (error.field === "rules" || error.field === "rule_fallback") setGeneral(error.message);
        else return false;
        return true;
      },
    });
    setSaving(false);
    if (saved) draft.reset();
  };

  const fallback = () => draft.value().rule_fallback;

  return (
    <div class="av-page-body av-surface">
      <div class="av-rulespage">
        <p class="av-rules-intro">The first matching rule decides whether a scan queues a file. Paths are relative to the library folder. Queued files a rule now denies are skipped; running jobs finish.</p>
        <Show when={general()}>{(message) => <Banner tone="danger">{message()}</Banner>}</Show>
        <RuleList rules={draft.value().rules} errors={errors()} disabled={saving()} onChange={(rules) => change({ rules })} />
        <div class="av-row">
          <Button icon="plus" disabled={saving()} onClick={() => change({ rules: [...draft.value().rules, { ...NEW_RULE }] })}>
            Add rule
          </Button>
        </div>
        <Field label="Files matching no rule">
          <div>
            <Segmented
              label="Files matching no rule"
              value={fallback()}
              disabled={saving()}
              onChange={(value) => change({ rule_fallback: value as RuleAction })}
              options={[
                { value: "allow", label: "Queue them", icon: "check", class: "av-allow" },
                { value: "deny", label: "Never queue them", icon: "ban", class: "av-deny" },
              ]}
            />
          </div>
        </Field>
      </div>
      <FormBar dirty={draft.dirty()} saving={saving()} saveLabel="Save rules" onSave={save} onDiscard={() => (clearErrors(), draft.reset())} />
    </div>
  );
}
