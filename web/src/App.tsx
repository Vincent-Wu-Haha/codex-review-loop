// Settings page adapted from the Astryx template.
// Copyright (c) Meta Platforms, Inc. and affiliates.

import {useCallback, useEffect, useRef, useState} from 'react';
import type {FormEvent} from 'react';
import {Banner} from '@astryxdesign/core/Banner';
import {Button} from '@astryxdesign/core/Button';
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
import {Selector} from '@astryxdesign/core/Selector';
import {Tab, TabList} from '@astryxdesign/core/TabList';
import {Table, proportional} from '@astryxdesign/core/Table';
import type {TableColumn} from '@astryxdesign/core/Table';
import {Heading, Text} from '@astryxdesign/core/Text';
import {TextInput} from '@astryxdesign/core/TextInput';

type Repository = {
  ID: number;
  Name: string;
  Reviewers: string[] | null;
  FeishuChatID: string;
  FeishuChatName: string;
  ReviewerLinks: Record<string, string> | null;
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
  waiting_for_ci: 'Waiting for CI',
  needs_attention: 'Needs attention',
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
  const [reviewers, setReviewers] = useState<string[]>([]);
  const [directory, setDirectory] = useState<ReviewerDirectory>();
  const [reviewerLinks, setReviewerLinks] = useState<Record<string, string>>({});
  const [loadingReviewers, setLoadingReviewers] = useState(false);
  const reviewerRequest = useRef(0);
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

  const pilot = dashboard?.PilotRepository;
  useEffect(() => {
    if (pilot) setRepository(current => current || pilot);
  }, [pilot]);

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
    setLoadingGroups(true);
    setStatus(undefined);
    try {
      const response = await fetch('/admin/feishu/groups');
      if (!response.ok) throw new Error((await response.text()).trim());
      setGroups(await response.json() as FeishuGroup[]);
    } catch (error) {
      setStatus({kind: 'error', message: error instanceof Error ? error.message : 'Unable to load Feishu groups.'});
    } finally {
      setLoadingGroups(false);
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
    setStatus(undefined);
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
      setStatus({kind:'error', message: error instanceof Error ? error.message : 'Unable to load reviewers.'});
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
    ])).map(value => ({value, label: '@' + value.slice('gitea:'.length) + ' · Gitea'})),
  ];

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving || !repository.trim() || unresolved || loadingReviewers) return;
    setSaving(true);
    setStatus(undefined);
    try {
      const response = await fetch('/admin/repositories', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({
          Repository: repository,
          Reviewers: reviewers.filter(value => value.startsWith('gitea:')).map(value => value.slice('gitea:'.length)).join(','),
          FeishuChatID: groupID,
          ReviewerLinks: Object.fromEntries(selectedMembers.map(id => [id, reviewerLinks[id]])),
        }),
      });
      if (!response.ok) throw new Error((await response.text()).trim());
      setStatus({kind: 'success', message: 'Repository enabled and webhook configured.'});
      setRepository('');
      setReviewers([]);
      setDirectory(undefined);
      setReviewerLinks({});
      setGroupID('');
      await refresh();
    } catch (error) {
      setStatus({kind: 'error', message: error instanceof Error ? error.message : 'Unable to save repository.'});
    } finally {
      setSaving(false);
    }
  }

  const repositories = Object.values(dashboard?.Repositories ?? {}).sort((a, b) => a.Name.localeCompare(b.Name));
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
            {status && <Banner status={status.kind} title={status.message} />}
            {section === sections[0] ? (
              <>
                <Grid columns={{minWidth: 320}} gap={10}>
                  <VStack gap={1}>
                    <Heading level={2}>Connect a repository</Heading>
                    <Text type="supporting" color="secondary">
                      Review Loop installs a Gitea webhook and requests review when a Codex session binds a pull request.
                    </Text>
                  </VStack>
                  <form onSubmit={save}>
                    <VStack gap={4}>
                      <TextInput label="Gitea repository" value={repository} onChange={value => {
                        setRepository(value);
                        resetReviewerOptions();
                        setReviewers([]);
                      }} placeholder="owner/repository" isRequired />
                      {dashboard?.FeishuGroupsAvailable ? (
                        <VStack gap={2}>
                          <HStack>
                            <Button label={groups ? 'Refresh Feishu groups' : 'Load Feishu groups'}
                              type="button" onClick={() => void loadGroups()} isLoading={loadingGroups} />
                          </HStack>
                          {(groups || groupID) && (
                            <Selector label="Feishu notification group" value={groupID} onChange={value => {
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
                        <MultiSelector label="Delegated reviewers" value={reviewers} onChange={setReviewers}
                          options={reviewerOptions} hasSearch isOptional isLoading={loadingReviewers}
                          placeholder="Select one or more reviewers"
                          emptyText="Load available reviewers to make a selection."
                          description={groupID
                            ? 'Select Feishu group members. Link each selected member to a Gitea account once.'
                            : 'Select a Feishu group or load eligible Gitea reviewers.'} />
                        <HStack>
                          <Button label={groupID ? 'Load group members' : 'Load Gitea reviewers'}
                            type="button" isDisabled={!repository.trim() || dashboard?.GiteaReady === false}
                            isLoading={loadingReviewers}
                            onClick={() => void loadReviewerOptions(repository, groupID)} />
                        </HStack>
                      </VStack>
                      {selectedMembers.map(id => (
                        <Selector key={id} label={'Gitea account for ' + (activeMembers.find(m => m.member_id === id)?.name || id)}
                          value={reviewerLinks[id] ?? ''} onChange={login => setReviewerLinks(links => ({...links, [id]: login}))}
                          options={(directory?.Accounts ?? []).map(account => ({
                            value: account.login,
                            label: account.full_name ? account.full_name + ' · @' + account.login : '@' + account.login,
                          }))}
                          placeholder="Link a Gitea account" hasSearch isRequired />
                      ))}
                      <HStack>
                        <Button label="Enable repository" variant="primary" type="submit"
                          isDisabled={!repository.trim() || dashboard?.GiteaReady === false || unresolved || loadingReviewers}
                          isLoading={saving} />
                      </HStack>
                    </VStack>
                  </form>
                </Grid>
                <Divider />
                <Grid columns={{minWidth: 320}} gap={10}>
                  <VStack gap={1}>
                    <Heading level={2}>Connected repositories</Heading>
                    <Text type="supporting" color="secondary">{dashboard?.Bound ?? 0} {dashboard?.Bound === 1 ? "pull request" : "pull requests"} bound to Codex sessions</Text>
                  </VStack>
                  {repositories.length === 0 ? (
                    <Text color="secondary">{dashboard ? 'No repositories connected.' : 'Loading repositories…'}</Text>
                  ) : (
                    <List density="balanced">
                      {repositories.map(repo => (
                        <ListItem key={repo.ID} label={repo.Name}
                          description={[
                            repo.Reviewers?.join(', ') || 'Gitea reviewers or team default',
                            repo.FeishuChatName,
                          ].filter(Boolean).join(' · ')}
                          onClick={() => {
                            setRepository(repo.Name);
                            resetReviewerOptions();
                            setReviewers((repo.Reviewers ?? []).map(giteaValue));
                            setGroupID(repo.FeishuChatID ?? '');
                            setStatus(undefined);
                            void loadReviewerOptions(repo.Name, repo.FeishuChatID ?? '');
                          }} />
                      ))}
                    </List>
                  )}
                </Grid>
              </>
            ) : section === sections[1] ? (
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
