// Settings page adapted from the Astryx template.
// Copyright (c) Meta Platforms, Inc. and affiliates.

import {useCallback, useEffect, useRef, useState} from 'react';
import type {FormEvent} from 'react';
import {Banner} from '@astryxdesign/core/Banner';
import {Button} from '@astryxdesign/core/Button';
import {Dialog, DialogHeader} from '@astryxdesign/core/Dialog';
import {Divider} from '@astryxdesign/core/Divider';
import {Grid} from '@astryxdesign/core/Grid';
import {useMediaQuery} from '@astryxdesign/core/hooks';
import {
  HStack,
  Layout,
  LayoutContent,
  LayoutHeader,
  LayoutPanel,
  StackItem,
  VStack,
} from '@astryxdesign/core/Layout';
import {List, ListItem} from '@astryxdesign/core/List';
import {MultiSelector} from '@astryxdesign/core/MultiSelector';
import {Pagination} from '@astryxdesign/core/Pagination';
import {Selector} from '@astryxdesign/core/Selector';
import {Tab, TabList} from '@astryxdesign/core/TabList';
import {Table, pixel, proportional} from '@astryxdesign/core/Table';
import type {TableColumn} from '@astryxdesign/core/Table';
import {Heading, Text} from '@astryxdesign/core/Text';
import {TextInput} from '@astryxdesign/core/TextInput';
import {ReviewerMappings} from './ReviewerMappings';

type Repository = {
  ID: number;
  Name: string;
  Reviewers: string[] | null;
  FeishuChatID: string;
  FeishuChatName: string;
};

type ReviewJob = Record<string, unknown> & {
  ID: string;
  Binding: string;
  Reviewer: string;
  Status: string;
  CreatedAt: string;
  FeishuStatus: string;
};

type Dashboard = {
  Repositories: Record<string, Repository>;
  Jobs: ReviewJob[];
  Bound: number;
  GiteaReady: boolean;
  FeishuReady: boolean;
  FeishuGroupsAvailable: boolean;
  PilotRepository: string;
  GiteaURL: string;
};

type FeishuGroup = {chat_id: string; name: string};
type ReviewerDirectory = {
  Accounts: {login: string; full_name: string}[];
  Members: {member_id: string; name: string}[];
  Links: Record<string, string>;
};

const giteaValue = (login: string) => 'gitea:' + login;
const memberValue = (id: string) => 'member:' + id;

const sections = ['Repositories', 'Connections', 'Activity'];
const labels: Record<string, string> = {
  queued: 'Waiting for host',
  dispatched: 'Awaiting session result',
  awaiting_update: 'Waiting for author update',
  waiting_for_ci: 'Waiting for CI',
  needs_attention: 'Needs attention',
  ready_for_review: 'Ready for direct review',
  review_requested: 'Review requested',
  stale: 'Superseded',
};

const columns: TableColumn<ReviewJob>[] = [
  {key: 'Binding', header: 'Pull request', width: proportional(3)},
  {key: 'Reviewer', header: 'Reviewer', width: proportional(2)},
  {key: 'StatusLabel', header: 'Status', width: proportional(2)},
  {key: 'Notice', header: 'Feishu', width: proportional(2)},
  {key: 'Time', header: 'Received', width: proportional(2)},
];

export default function App() {
  const isNarrow = useMediaQuery('(max-width: 768px)');
  const [section, setSection] = useState(sections[0]);
  const [dashboard, setDashboard] = useState<Dashboard>();
  const [repository, setRepository] = useState('');
  const [mode, setMode] = useState<'create' | 'update'>();
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(10);
  const [editorError, setEditorError] = useState('');
  const [reviewers, setReviewers] = useState<string[]>([]);
  const [directory, setDirectory] = useState<ReviewerDirectory>();
  const [reviewerLinks, setReviewerLinks] = useState<Record<string, string>>({});
  const [loadingReviewers, setLoadingReviewers] = useState(false);
  const reviewerRequest = useRef(0);
  const groupRequest = useRef(0);
  const [groups, setGroups] = useState<FeishuGroup[]>();
  const [groupID, setGroupID] = useState('');
  const [loadingGroups, setLoadingGroups] = useState(false);
  const [giteaToken, setGiteaToken] = useState('');
  const [appID, setAppID] = useState('');
  const [appSecret, setAppSecret] = useState('');
  const [hookURL, setHookURL] = useState('');
  const [hookSecret, setHookSecret] = useState('');
  const [savingConnections, setSavingConnections] = useState(false);
  const [status, setStatus] = useState<{kind: 'error' | 'success'; message: string}>();
  const [saving, setSaving] = useState(false);
  const [loading, setLoading] = useState(false);

  const refresh = useCallback(async () => {
    setLoading(true);
    try {
      const response = await fetch('/admin/state');
      if (!response.ok) throw new Error('Unable to load the dashboard.');
      setDashboard(await response.json() as Dashboard);
    } catch (error) {
      setStatus({kind: 'error', message: String(error)});
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  async function saveConnections(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (savingConnections) return;
    setSavingConnections(true);
    setStatus(undefined);
    try {
      const response = await fetch('/admin/settings', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({
          GiteaToken: giteaToken, FeishuAppID: appID, FeishuAppSecret: appSecret,
          FeishuWebhookURL: hookURL, FeishuSignSecret: hookSecret,
        }),
      });
      if (!response.ok) throw new Error((await response.text()).trim());
      setGiteaToken('');
      setAppID('');
      setAppSecret('');
      setHookURL('');
      setHookSecret('');
      setGroups(undefined);
      setStatus({kind: 'success', message: 'Connection settings saved.'});
      await refresh();
    } catch (error) {
      setStatus({kind: 'error', message: error instanceof Error ? error.message : 'Unable to save connections.'});
    } finally {
      setSavingConnections(false);
    }
  }

  async function loadGroups() {
    const request = ++groupRequest.current;
    setLoadingGroups(true);
    setEditorError('');
    try {
      const response = await fetch('/admin/feishu/groups');
      if (!response.ok) throw new Error((await response.text()).trim());
      const data = await response.json() as FeishuGroup[];
      if (request === groupRequest.current) setGroups(data);
    } catch (error) {
      if (request === groupRequest.current) setEditorError(error instanceof Error ? error.message : 'Unable to load Feishu groups.');
    } finally {
      if (request === groupRequest.current) setLoadingGroups(false);
    }
  }

  function resetReviewerOptions() {
    reviewerRequest.current++;
    setLoadingReviewers(false);
    setDirectory(undefined);
    setReviewerLinks({});
    setReviewers(value => value.map(selected => {
      if (selected.startsWith('gitea:')) return selected;
      const login = reviewerLinks[selected.slice('member:'.length)];
      return login ? giteaValue(login) : '';
    }).filter(Boolean));
  }

  async function loadReviewerOptions(nextRepo: string, nextGroup: string) {
    if (!nextRepo.trim()) return;
    const request = ++reviewerRequest.current;
    setLoadingReviewers(true);
    setEditorError('');
    try {
      const query = new URLSearchParams({repo: nextRepo, group: nextGroup});
      const response = await fetch('/admin/reviewer-options?' + query);
      if (!response.ok) throw new Error((await response.text()).trim());
      const data = await response.json() as ReviewerDirectory;
      if (request !== reviewerRequest.current) return;
      setDirectory(data);
      setReviewerLinks(data.Links);
      setReviewers(value => value.map(selected => {
        if (!selected.startsWith('gitea:')) return selected;
        const login = selected.slice('gitea:'.length);
        const match = data.Members.find(member => data.Links[member.member_id]?.toLowerCase() === login.toLowerCase());
        return match ? memberValue(match.member_id) : selected;
      }));
    } catch (error) {
      if (request !== reviewerRequest.current) return;
      setEditorError(error instanceof Error ? error.message : 'Unable to load reviewers.');
    } finally {
      if (request === reviewerRequest.current) setLoadingReviewers(false);
    }
  }

  const selectedMembers = reviewers.filter(value => value.startsWith('member:')).map(value => value.slice('member:'.length));
  const unresolved = selectedMembers.some(id => !reviewerLinks[id]);
  const activeMembers = directory?.Members ?? [];
  const reviewerOptions = [
    ...activeMembers.map(member => ({
      value: memberValue(member.member_id),
      label: reviewerLinks[member.member_id]
        ? member.name + ' · @' + reviewerLinks[member.member_id]
        : member.name || member.member_id,
    })),
    ...Array.from(new Set([
      ...(directory?.Accounts ?? []).map(account => giteaValue(account.login)),
      ...reviewers.filter(value => value.startsWith('gitea:')),
    ])).map(value => ({value, label: '@' + value.slice('gitea:'.length)})),
  ];

  function openEditor(existing?: Repository) {
    resetReviewerOptions();
    setEditorError('');
    const pilot = dashboard?.PilotRepository ?? '';
    setRepository(existing?.Name ?? (dashboard?.Repositories[pilot] ? '' : pilot));
    setReviewers((existing?.Reviewers ?? []).map(giteaValue));
    setGroupID(existing?.FeishuChatID ?? '');
    setMode(existing ? 'update' : 'create');
    if (dashboard?.FeishuGroupsAvailable && !groups) void loadGroups();
    if (existing && dashboard?.GiteaReady && (!existing.FeishuChatID || dashboard.FeishuGroupsAvailable)) {
      void loadReviewerOptions(existing.Name, existing.FeishuChatID ?? '');
    }
  }

  function closeEditor() {
    if (saving) return;
    reviewerRequest.current++;
    groupRequest.current++;
    setLoadingGroups(false);
    setMode(undefined);
  }

  let slug = repository.trim().replace(/\/$/, '');
  const giteaPrefix = dashboard?.GiteaURL && dashboard.GiteaURL + '/';
  if (giteaPrefix && slug.startsWith(giteaPrefix)) slug = slug.slice(giteaPrefix.length);
  slug = slug.replace(/\.git$/, '').toLowerCase();
  const duplicate = mode === 'create' && !!dashboard && Object.hasOwn(dashboard.Repositories, slug);
  const canSave = /^[a-z0-9][a-z0-9_.-]*\/[a-z0-9][a-z0-9_.-]*$/.test(slug) && !!dashboard?.GiteaReady && !duplicate && !unresolved && !loadingReviewers && !loadingGroups;

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving || !mode || !canSave) return;
    setSaving(true);
    setEditorError('');
    setStatus(undefined);
    try {
      const response = await fetch('/admin/repositories', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({
          Mode: mode,
          Repository: repository,
          Reviewers: reviewers.map(value => value.startsWith('gitea:')
            ? value.slice('gitea:'.length)
            : reviewerLinks[value.slice('member:'.length)]).join(','),
          FeishuChatID: groupID,
          ReviewerLinks: Object.fromEntries(selectedMembers.map(id => [id, reviewerLinks[id]])),
        }),
      });
      if (!response.ok) throw new Error((await response.text()).trim());
      setMode(undefined);
      setStatus({kind: 'success', message: mode === 'create'
        ? 'Repository connected and webhook enabled.' : 'Repository settings saved.'});
      await refresh();
    } catch (error) {
      setEditorError(error instanceof Error ? error.message : 'Unable to save repository.');
    } finally {
      setSaving(false);
    }
  }

  const repositories = Object.values(dashboard?.Repositories ?? {}).sort((a, b) => a.Name.localeCompare(b.Name));
  const terms = search.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const matches = repositories.filter(repo => {
    const fields = [repo.Name, ...(repo.Reviewers ?? []), repo.FeishuChatName].join(' ').toLowerCase();
    return terms.every(term => fields.includes(term));
  });
  const currentPage = Math.min(page, Math.max(1, Math.ceil(matches.length / pageSize)));
  const pageStart = (currentPage - 1) * pageSize;
  const pageRows = matches.slice(pageStart, pageStart + pageSize);
  const reviewerLabel = (repo: Repository) => repo.Reviewers?.map(login => '@' + login).join(', ') || 'Gitea or team default';
  const editButton = (repo: Repository) => (
    <Button label="Edit" aria-label={'Edit ' + repo.Name} size="sm" variant="ghost"
      onClick={() => openEditor(repo)} isDisabled={saving} />
  );
  const repositoryColumns: TableColumn<Repository>[] = [
    {key: 'Name', header: 'Repository', width: proportional(3, {minWidth: 190})},
    {key: 'Reviewers', header: 'Reviewers', width: proportional(2, {minWidth: 135}), renderCell: reviewerLabel},
    {key: 'FeishuChatName', header: 'Feishu group', width: proportional(2, {minWidth: 100}), renderCell: repo => repo.FeishuChatName || '—'},
    {key: 'Actions', header: 'Actions', width: pixel(92), align: 'end', renderCell: editButton},
  ];

  function updateSearch(value: string) {
    setSearch(value);
    setPage(1);
  }

  const rows = (dashboard?.Jobs ?? []).map(job => ({
    ...job,
    StatusLabel: labels[job.Status] ?? job.Status,
    Notice: job.FeishuStatus ? job.FeishuStatus.replaceAll('_', ' ') : '—',
    Time: new Date(job.CreatedAt).toLocaleString(),
  }));

  return (
    <Layout
      height="fill"
      contentWidth={1440}
      header={
        <LayoutHeader hasDivider>
          <HStack vAlign="center">
            <StackItem size="fill"><Heading level={1}>Review Loop</Heading></StackItem>
            <Button label="Refresh" onClick={() => void refresh()} isLoading={loading} />
          </HStack>
        </LayoutHeader>
      }
      start={
        isNarrow ? undefined : (
          <LayoutPanel hasDivider={false} width={260} padding={2}>
            <List density="balanced">
              {sections.map(name => (
                <ListItem key={name} label={name} isSelected={section === name} onClick={() => setSection(name)} />
              ))}
            </List>
          </LayoutPanel>
        )
      }
      content={
        <LayoutContent padding={4}>
          <VStack gap={4}>
            {isNarrow && (
              <VStack hAlign="center">
                <TabList value={section} onChange={setSection}>
                  {sections.map(name => <Tab key={name} value={name} label={name} />)}
                </TabList>
              </VStack>
            )}
            {dashboard && !dashboard.GiteaReady && (
              <Banner status="warning" title="Gitea access needs setup"
                description="Set REVIEW_GITEA_TOKEN on the controller before connecting a repository." />
            )}
            {status && <Banner status={status.kind} title={status.message}
              isDismissable={status.kind === 'success'} onDismiss={() => setStatus(undefined)} />}
            {section === sections[0] ? (
              <VStack gap={4}>
                <HStack hAlign="between" vAlign="center" gap={2} wrap="wrap">
                  <VStack gap={1}>
                    <Heading level={2}>Repositories</Heading>
                    {dashboard && (
                      <Text type="supporting" color="secondary">
                        {repositories.length} connected · {dashboard.Bound} {dashboard.Bound === 1 ? 'bound pull request' : 'bound pull requests'}
                      </Text>
                    )}
                  </VStack>
                  <Button label="Add repository" variant="primary" isDisabled={!dashboard?.GiteaReady || saving}
                    onClick={() => openEditor()} />
                </HStack>
                <TextInput label="Search repositories" type="search" hasClear
                  width={isNarrow ? '100%' : 400} placeholder="Repository, reviewer, or Feishu group"
                  value={search} onChange={updateSearch} />
                {!dashboard ? (
                  <Text color="secondary">{loading ? 'Loading repositories…' : 'Repository list unavailable.'}</Text>
                ) : !pageRows.length ? (
                  <VStack gap={1} padding={3} hAlign="center">
                    <Heading level={3}>{terms.length ? 'No matching repositories' : 'No connected repositories'}</Heading>
                    <Text color="secondary">{terms.length ? 'Try a different name, reviewer, or group.' : 'Add a repository to enable PR reviews.'}</Text>
                    {terms.length > 0 && <Button label="Clear search" variant="ghost" onClick={() => updateSearch('')} />}
                  </VStack>
                ) : (
                  <>
                    {isNarrow ? (
                      <List density="balanced">
                        {pageRows.map(repo => (
                          <ListItem key={repo.ID} label={repo.Name}
                            description={<VStack gap={0.5}>
                              <Text type="supporting" color="secondary">{reviewerLabel(repo)}</Text>
                              {repo.FeishuChatName && <Text type="supporting" color="secondary">Feishu · {repo.FeishuChatName}</Text>}
                            </VStack>} endContent={editButton(repo)} />
                        ))}
                      </List>
                    ) : (
                      <Table data={pageRows} columns={repositoryColumns} idKey="ID" density="compact" hasHover
                        rowIndexStart={pageStart + 1} rowCount={matches.length} />
                    )}
                    <Pagination label="Repository pages" variant="count" size="sm" page={currentPage}
                      totalItems={matches.length} pageSize={pageSize} pageSizeOptions={[10, 25, 50]}
                      onChange={setPage} onPageSizeChange={size => { setPageSize(size); setPage(1); }} />
                  </>
                )}
                {mode && (
                  <Dialog isOpen onOpenChange={closeEditor} purpose="form" width={560} maxHeight="90dvh" padding={4}>
                    <VStack gap={4}>
                      <DialogHeader title={mode === 'update' ? 'Edit repository' : 'Add repository'} onOpenChange={closeEditor}
                        subtitle={mode === 'update' ? repository : 'Connect a Gitea repository and configure its review routing.'} />
                      <form onSubmit={save}>
                        <VStack gap={4}>
                          {editorError && <Banner status="error" title={editorError} />}
                          {mode === 'create' && (
                            <TextInput label="Gitea repository" value={repository} onChange={value => {
                              setRepository(value);
                              setEditorError('');
                              resetReviewerOptions();
                              setReviewers([]);
                            }} placeholder="owner/repository or Gitea URL" isRequired isReadOnly={saving}
                              status={duplicate ? {type: 'error', message: 'Already connected. Use Edit in the repository list.'} : undefined} />
                          )}
                          {dashboard?.FeishuGroupsAvailable ? (
                            <VStack gap={2}>
                              <HStack>
                                <Button label={groups ? 'Refresh Feishu groups' : 'Load Feishu groups'}
                                  type="button" onClick={() => void loadGroups()} isLoading={loadingGroups} isDisabled={saving} />
                              </HStack>
                              {(groups || groupID) && (
                                <Selector label="Feishu notification group" value={groupID} isDisabled={saving} onChange={value => {
                                    resetReviewerOptions();
                                    setGroupID(value);
                                    void loadReviewerOptions(repository, value);
                                  }}
                                  options={[
                                    {value: '', label: 'No group selected'},
                                    ...(groupID && !groups?.some(group => group.chat_id === groupID)
                                      ? [{value: groupID, label: repositories.find(repo => repo.FeishuChatID === groupID)?.FeishuChatName || 'Current group'}]
                                      : []),
                                    ...(groups ?? []).map(group => ({value: group.chat_id, label: group.name || group.chat_id})),
                                  ]} hasSearch isOptional />
                              )}
                              {groups?.length === 0 && <Text type="supporting">The app bot has no visible groups.</Text>}
                            </VStack>
                          ) : (
                            <Text type="supporting" color="secondary">
                              {dashboard?.FeishuReady
                                ? 'Feishu uses the notification destination configured on the controller.'
                                : 'Connect a Feishu app on the controller to list the bot’s groups here.'}
                            </Text>
                          )}
                          <VStack gap={2}>
                            <MultiSelector label="Delegated reviewers" value={reviewers} isDisabled={saving} onChange={setReviewers}
                              options={reviewerOptions} triggerDisplay="labels" hasSearch isOptional isLoading={loadingReviewers}
                              placeholder="Select one or more reviewers"
                              emptyText="Load available reviewers to make a selection."
                              description={groupID
                                ? 'Select Feishu group members. Link each selected member to a Gitea account once.'
                                : 'Select a Feishu group or load eligible Gitea reviewers.'} />
                            <HStack>
                              <Button label={groupID ? 'Load group members' : 'Load Gitea reviewers'}
                                type="button" isDisabled={!repository.trim() || !dashboard?.GiteaReady || saving}
                                isLoading={loadingReviewers}
                                onClick={() => void loadReviewerOptions(repository, groupID)} />
                            </HStack>
                          </VStack>
                          {selectedMembers.map(id => (
                            <Selector key={id} label={'Gitea account for ' + (activeMembers.find(m => m.member_id === id)?.name || id)}
                              value={reviewerLinks[id] ?? ''} isDisabled={saving} onChange={login => setReviewerLinks(links => ({...links, [id]: login}))}
                              options={(directory?.Accounts ?? []).map(account => ({
                                value: account.login,
                                label: account.full_name ? account.full_name + ' · @' + account.login : '@' + account.login,
                              }))}
                              placeholder="Link a Gitea account" hasSearch isRequired />
                          ))}
                          <HStack hAlign="end" gap={2} wrap="wrap">
                            <Button label="Cancel" type="button" onClick={closeEditor} isDisabled={saving} />
                            <Button label={mode === 'update' ? 'Save changes' : 'Connect repository'} variant="primary"
                              type="submit" isDisabled={!canSave} isLoading={saving} />
                          </HStack>
                        </VStack>
                      </form>
                    </VStack>
                  </Dialog>
                )}
              </VStack>
            ) : section === sections[1] ? (
              <VStack gap={4}>
                <ReviewerMappings ready={Boolean(dashboard?.GiteaReady && dashboard.FeishuGroupsAvailable)} />
                <Divider />
                <form onSubmit={saveConnections}>
                <VStack gap={4}>
                  <Grid columns={{minWidth: 320}} gap={10}>
                    <VStack gap={1}>
                      <Heading level={2}>Gitea access</Heading>
                      <Text type="supporting" color="secondary">
                        {dashboard?.GiteaReady ? 'An access token is configured.' : 'An access token is required.'}
                        {' '}Use a token with repository administration access to install the webhook.
                      </Text>
                    </VStack>
                    <TextInput label="Gitea access token" type="password" value={giteaToken}
                      autoComplete="off" onChange={setGiteaToken} />
                  </Grid>
                  <Divider />
                  <Grid columns={{minWidth: 320}} gap={10}>
                    <VStack gap={1}>
                      <Heading level={2}>Feishu application</Heading>
                      <Text type="supporting" color="secondary">
                        Enter an enterprise app bot to list its groups. Choose a group on the Repositories page after saving.
                      </Text>
                    </VStack>
                    <VStack gap={4}>
                      <TextInput label="Feishu App ID" value={appID} onChange={setAppID} placeholder="cli_…" />
                      <TextInput label="Feishu App Secret" type="password" value={appSecret}
                        autoComplete="off" onChange={setAppSecret} />
                    </VStack>
                  </Grid>
                  <Divider />
                  <Grid columns={{minWidth: 320}} gap={10}>
                    <VStack gap={1}>
                      <Heading level={2}>Feishu group webhook</Heading>
                      <Text type="supporting" color="secondary">
                        Use a custom bot webhook for a single fallback group.
                      </Text>
                    </VStack>
                    <VStack gap={4}>
                      <TextInput label="Webhook URL" type="password" value={hookURL} autoComplete="off" onChange={setHookURL} />
                      <TextInput label="Signing secret" type="password" value={hookSecret}
                        autoComplete="off" onChange={setHookSecret} isOptional />
                    </VStack>
                  </Grid>
                  <HStack>
                    <Button label="Save connection settings" variant="primary" type="submit"
                      isLoading={savingConnections} isDisabled={!(giteaToken || appID || hookURL)} />
                  </HStack>
                </VStack>
                </form>
              </VStack>
            ) : (
              <VStack gap={2}>
                <Heading level={2}>Review activity</Heading>
                {rows.length > 0 ? (
                  <Table data={rows} columns={columns} idKey="ID" hasHover />
                ) : (
                  <Text color="secondary">{dashboard ? 'No review jobs received.' : 'Loading activity…'}</Text>
                )}
              </VStack>
            )}
          </VStack>
        </LayoutContent>
      }
    />
  );
}
