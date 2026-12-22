// Settings page adapted from the Astryx template.
// Copyright (c) Meta Platforms, Inc. and affiliates.

import {useCallback, useEffect, useState} from 'react';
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
import {Tab, TabList} from '@astryxdesign/core/TabList';
import {Table, proportional} from '@astryxdesign/core/Table';
import type {TableColumn} from '@astryxdesign/core/Table';
import {Heading, Text} from '@astryxdesign/core/Text';
import {TextInput} from '@astryxdesign/core/TextInput';

type Repository = {
  ID: number;
  Name: string;
  Reviewers: string[] | null;
};

type ReviewJob = Record<string, unknown> & {
  ID: string;
  Binding: string;
  Reviewer: string;
  Status: string;
  CreatedAt: string;
};

type Dashboard = {
  Repositories: Record<string, Repository>;
  Jobs: ReviewJob[];
  Bound: number;
};

const sections = ['Repositories', 'Activity'];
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
  {key: 'Time', header: 'Received', width: proportional(2)},
];

export default function App() {
  const isNarrow = useMediaQuery('(max-width: 768px)');
  const [section, setSection] = useState(sections[0]);
  const [dashboard, setDashboard] = useState<Dashboard>();
  const [repository, setRepository] = useState('');
  const [reviewers, setReviewers] = useState('');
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

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving || !repository.trim()) return;
    setSaving(true);
    setStatus(undefined);
    try {
      const response = await fetch('/admin/repositories', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({Repository: repository, Reviewers: reviewers}),
      });
      if (!response.ok) throw new Error((await response.text()).trim());
      setStatus({kind: 'success', message: 'Repository enabled and webhook configured.'});
      setRepository('');
      setReviewers('');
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
                      <TextInput label="Gitea repository" value={repository} onChange={setRepository}
                        placeholder="owner/repository" isRequired />
                      <TextInput label="Delegated reviewers" value={reviewers} onChange={setReviewers}
                        description="Comma-separated Gitea usernames. Leave empty to use requested reviewers or team defaults."
                        isOptional />
                      <HStack>
                        <Button label="Enable repository" variant="primary" type="submit"
                          isDisabled={!repository.trim()} isLoading={saving} />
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
                      {repositories.map(repo => <ListItem key={repo.ID} label={repo.Name}
                        description={repo.Reviewers?.join(', ') || 'Gitea reviewers or team default'} />)}
                    </List>
                  )}
                </Grid>
              </>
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
